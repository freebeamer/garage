package garage

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/freebeamer/accounts/pkg/token"
	"github.com/google/uuid"
)

// Verifier checks access tokens; *token.RemoteVerifier in production.
type Verifier interface {
	Verify(ctx context.Context, raw string) (token.Claims, error)
}

type Config struct {
	Store    *Store
	Verifier Verifier
	// InternalToken authorizes the service-to-service API on its own
	// listener. Empty disables it.
	InternalToken string
	// Services are published at /.well-known/freebeamer.
	Services Services
	// Federation, if set, publishes the server's identity there too.
	Federation *Federation
}

type Server struct {
	store         *Store
	verifier      Verifier
	internalToken string
	mux           *http.ServeMux
	internal      *http.ServeMux
	services      Services
	federation    *Federation
}

func NewServer(cfg Config) (*Server, error) {
	if cfg.Store == nil || cfg.Verifier == nil {
		return nil, errors.New("garage: store and verifier are required")
	}
	if err := cfg.Services.Validate(); err != nil {
		return nil, err
	}
	if err := cfg.Federation.validate(cfg.Services); err != nil {
		return nil, err
	}
	s := &Server{store: cfg.Store, verifier: cfg.Verifier, internalToken: cfg.InternalToken,
		mux: http.NewServeMux(), internal: http.NewServeMux(), services: cfg.Services, federation: cfg.Federation}
	m := s.mux
	m.HandleFunc("GET /healthz", s.healthz)
	m.HandleFunc("GET /.well-known/freebeamer", s.discovery)
	m.HandleFunc("GET /v1/garage", s.member("", s.getGarage))
	m.HandleFunc("PUT /v1/garage", s.member("garage.manage", s.updateGarage))
	m.HandleFunc("GET /v1/garage/settings", s.member("", s.getSettings))
	m.HandleFunc("PUT /v1/garage/settings", s.member("garage.manage", s.updateSettings))
	m.HandleFunc("GET /v1/garage/settings/audit", s.member("garage.manage", s.settingsAudit))
	m.HandleFunc("GET /v1/garage/devices", s.member("", s.listDevices))
	m.HandleFunc("POST /v1/garage/devices", s.member("devices.pair", s.addDevice))
	m.HandleFunc("PATCH /v1/garage/devices/{device}", s.member("devices.pair", s.renameDevice))
	m.HandleFunc("DELETE /v1/garage/devices/{device}", s.member("devices.pair", s.retireDevice))
	s.internal.HandleFunc("GET /internal/v1/garages/{garage}/settings", s.requireInternal(s.internalSettings))
	return s, nil
}

func (s *Server) Handler() http.Handler         { return s.mux }
func (s *Server) InternalHandler() http.Handler { return s.internal }

// Serve runs the public listener and, when an internal token is set,
// the internal one, until ctx is cancelled.
func (s *Server) Serve(ctx context.Context, addr, internalAddr string) error {
	servers := []*http.Server{{Addr: addr, Handler: s.mux, ReadHeaderTimeout: 10 * time.Second}}
	if s.internalToken != "" && internalAddr != "" {
		servers = append(servers, &http.Server{Addr: internalAddr, Handler: s.internal, ReadHeaderTimeout: 10 * time.Second})
	}
	errCh := make(chan error, len(servers))
	for _, srv := range servers {
		go func() { errCh <- srv.ListenAndServe() }()
	}
	var err error
	select {
	case err = <-errCh:
	case <-ctx.Done():
	}
	shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	for _, srv := range servers {
		if serr := srv.Shutdown(shutdown); err == nil {
			err = serr
		}
	}
	return err
}

// ---- plumbing ----

type errorBody struct {
	Error   string `json:"error"`
	Message string `json:"message,omitempty"`
}

func writeJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(body)
}

func writeError(w http.ResponseWriter, status int, code, message string) {
	writeJSON(w, status, errorBody{Error: code, Message: message})
}

func internalError(w http.ResponseWriter, r *http.Request, err error) {
	log.Printf("garage: %s %s: %v", r.Method, r.URL.Path, err)
	writeError(w, http.StatusInternalServerError, "internal", "")
}

func decode(w http.ResponseWriter, r *http.Request, into any) bool {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10))
	dec.DisallowUnknownFields()
	if err := dec.Decode(into); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return false
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return false
	}
	return true
}

// caller is the authenticated member a request acts for. Everything is
// scoped to the garage in their token; there is no garage ID in the
// public URLs, so one garage's members can't address another's data.
type caller struct {
	garageID uuid.UUID
	actor    Actor
	claims   token.Claims
}

type memberHandler func(w http.ResponseWriter, r *http.Request, c caller)

// member verifies the access token and, when right is set, that the
// token grants it. Rights come from the token, so a role change takes
// effect within one access-token lifetime (15 minutes).
func (s *Server) member(right string, next memberHandler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		raw, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		if !ok || raw == "" {
			writeError(w, http.StatusUnauthorized, "unauthorized", "missing bearer token")
			return
		}
		claims, err := s.verifier.Verify(r.Context(), raw)
		if err != nil {
			writeError(w, http.StatusUnauthorized, "unauthorized", "invalid or expired access token")
			return
		}
		garageID, gerr := uuid.Parse(claims.GarageID)
		accountID, aerr := uuid.Parse(claims.AccountID)
		if gerr != nil || aerr != nil {
			writeError(w, http.StatusUnauthorized, "unauthorized", "")
			return
		}
		if right != "" && !claims.Has(right) {
			writeError(w, http.StatusForbidden, "forbidden", "requires "+right)
			return
		}
		next(w, r, caller{garageID: garageID, actor: Actor{AccountID: accountID, Name: claims.Name}, claims: claims})
	}
}

func (s *Server) requireInternal(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		raw, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		if s.internalToken == "" || !ok || subtle.ConstantTimeCompare([]byte(raw), []byte(s.internalToken)) != 1 {
			writeError(w, http.StatusUnauthorized, "unauthorized", "")
			return
		}
		next(w, r)
	}
}

// storeError maps store errors to responses; it reports whether it
// wrote one.
func storeError(w http.ResponseWriter, r *http.Request, err error) bool {
	switch {
	case err == nil:
		return false
	case errors.Is(err, ErrNotFound):
		writeError(w, http.StatusNotFound, "not_found", "")
	case errors.Is(err, ErrInvalid):
		writeError(w, http.StatusBadRequest, "invalid", err.Error())
	case errors.Is(err, ErrDeviceInUse):
		writeError(w, http.StatusConflict, "device_in_use", "that relay client is already paired to a garage")
	case errors.Is(err, ErrDeviceRetired):
		writeError(w, http.StatusConflict, "device_retired", "")
	default:
		internalError(w, r, err)
	}
	return true
}

// ---- handlers ----

func (s *Server) healthz(w http.ResponseWriter, r *http.Request) {
	if err := s.store.Ping(r.Context()); err != nil {
		writeError(w, http.StatusServiceUnavailable, "database_unavailable", "")
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

func (s *Server) getGarage(w http.ResponseWriter, r *http.Request, c caller) {
	g, err := s.store.Garage(r.Context(), c.garageID)
	if !storeError(w, r, err) {
		writeJSON(w, http.StatusOK, g)
	}
}

func (s *Server) updateGarage(w http.ResponseWriter, r *http.Request, c caller) {
	var d GarageDetails
	if !decode(w, r, &d) {
		return
	}
	g, err := s.store.UpdateGarage(r.Context(), c.garageID, d, c.actor)
	if !storeError(w, r, err) {
		writeJSON(w, http.StatusOK, g)
	}
}

func (s *Server) getSettings(w http.ResponseWriter, r *http.Request, c caller) {
	st, err := s.store.Settings(r.Context(), c.garageID)
	if !storeError(w, r, err) {
		writeJSON(w, http.StatusOK, st)
	}
}

type settingsRequest struct {
	IncomingTransfersEnabled *bool `json:"incoming_transfers_enabled"`
}

func (s *Server) updateSettings(w http.ResponseWriter, r *http.Request, c caller) {
	var req settingsRequest
	if !decode(w, r, &req) {
		return
	}
	if req.IncomingTransfersEnabled == nil {
		writeError(w, http.StatusBadRequest, "invalid", "incoming_transfers_enabled is required")
		return
	}
	st, err := s.store.SetIncomingTransfers(r.Context(), c.garageID, *req.IncomingTransfersEnabled, c.actor)
	if !storeError(w, r, err) {
		writeJSON(w, http.StatusOK, st)
	}
}

func (s *Server) settingsAudit(w http.ResponseWriter, r *http.Request, c caller) {
	limit := 100
	if v := r.URL.Query().Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > 1000 {
			writeError(w, http.StatusBadRequest, "invalid", "limit must be 1–1000")
			return
		}
		limit = n
	}
	entries, err := s.store.SettingsAudit(r.Context(), c.garageID, limit)
	if !storeError(w, r, err) {
		writeJSON(w, http.StatusOK, map[string]any{"entries": entries})
	}
}

func (s *Server) listDevices(w http.ResponseWriter, r *http.Request, c caller) {
	devices, err := s.store.Devices(r.Context(), c.garageID, r.URL.Query().Get("include_retired") == "true")
	if !storeError(w, r, err) {
		writeJSON(w, http.StatusOK, map[string]any{"devices": devices})
	}
}

type deviceRequest struct {
	RelayClientID string `json:"relay_client_id"`
	Label         string `json:"label"`
	Kind          string `json:"kind"`
}

func (s *Server) addDevice(w http.ResponseWriter, r *http.Request, c caller) {
	var req deviceRequest
	if !decode(w, r, &req) {
		return
	}
	d, err := s.store.AddDevice(r.Context(), c.garageID, req.RelayClientID, req.Label, req.Kind, c.actor)
	if !storeError(w, r, err) {
		writeJSON(w, http.StatusCreated, d)
	}
}

type renameRequest struct {
	Label string `json:"label"`
}

func (s *Server) deviceID(w http.ResponseWriter, r *http.Request) (uuid.UUID, bool) {
	id, err := uuid.Parse(r.PathValue("device"))
	if err != nil {
		writeError(w, http.StatusNotFound, "not_found", "")
		return uuid.Nil, false
	}
	return id, true
}

func (s *Server) renameDevice(w http.ResponseWriter, r *http.Request, c caller) {
	id, ok := s.deviceID(w, r)
	if !ok {
		return
	}
	var req renameRequest
	if !decode(w, r, &req) {
		return
	}
	d, err := s.store.RenameDevice(r.Context(), c.garageID, id, req.Label)
	if !storeError(w, r, err) {
		writeJSON(w, http.StatusOK, d)
	}
}

func (s *Server) retireDevice(w http.ResponseWriter, r *http.Request, c caller) {
	id, ok := s.deviceID(w, r)
	if !ok {
		return
	}
	d, err := s.store.RetireDevice(r.Context(), c.garageID, id, c.actor)
	if !storeError(w, r, err) {
		writeJSON(w, http.StatusOK, d)
	}
}

// internalSettings lets the vehicles service read a garage's settings
// (it caches them for up to 30 seconds).
func (s *Server) internalSettings(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(r.PathValue("garage"))
	if err != nil {
		writeError(w, http.StatusNotFound, "not_found", "")
		return
	}
	st, err := s.store.Settings(r.Context(), id)
	if !storeError(w, r, err) {
		writeJSON(w, http.StatusOK, st)
	}
}
