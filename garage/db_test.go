package garage

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/freebeamer/accounts/accounts"
	"github.com/freebeamer/accounts/pkg/token"
	"github.com/freebeamer/auth/auth"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Database tests need a PostgreSQL the tests may create and drop
// schemas in, e.g.
//
//	FREEBEAMER_GARAGE_TEST_DATABASE_URL=postgres://test:test@127.0.0.1:5432/garage_test?sslmode=disable go test ./...
const testDBEnv = "FREEBEAMER_GARAGE_TEST_DATABASE_URL"

// testPool returns a pool on a fresh schema, dropped after the test.
func testPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	url := os.Getenv(testDBEnv)
	if url == "" {
		t.Skipf("%s not set", testDBEnv)
	}
	ctx := context.Background()
	schema := "t_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	admin, err := pgxpool.New(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := admin.Exec(ctx, "CREATE SCHEMA "+schema); err != nil {
		t.Fatal(err)
	}
	cfg, _ := pgxpool.ParseConfig(url)
	cfg.ConnConfig.RuntimeParams["search_path"] = schema
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		pool.Close()
		admin.Exec(context.Background(), "DROP SCHEMA "+schema+" CASCADE")
		admin.Close()
	})
	return pool
}

func testStore(t *testing.T) *Store {
	t.Helper()
	pool := testPool(t)
	ctx := context.Background()
	if err := Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	if err := Migrate(ctx, pool); err != nil {
		t.Fatalf("second migrate must be a no-op: %v", err)
	}
	return NewStore(pool)
}

func mustGarage(t *testing.T, s *Store, name string, owner uuid.UUID) Garage {
	t.Helper()
	g, err := s.CreateGarage(context.Background(), GarageDetails{Name: name}, func(uuid.UUID) (uuid.UUID, error) { return owner, nil })
	if err != nil {
		t.Fatal(err)
	}
	return g
}

func TestStoreCreateGarage(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	owner := uuid.New()

	var seen uuid.UUID
	g, err := s.CreateGarage(ctx, GarageDetails{Name: "  Bavaria Tuning ", Phone: " 123 "}, func(id uuid.UUID) (uuid.UUID, error) {
		seen = id
		return owner, nil
	})
	if err != nil || g.Name != "Bavaria Tuning" || g.Phone != "123" || seen != g.ID {
		t.Fatalf("create: %+v %v", g, err)
	}
	st, err := s.Settings(ctx, g.ID)
	if err != nil || !st.IncomingTransfersEnabled || st.UpdatedBy != owner {
		t.Fatalf("default settings: %+v %v", st, err)
	}

	// If making the owner fails, nothing is stored.
	var failedID uuid.UUID
	_, err = s.CreateGarage(ctx, GarageDetails{Name: "Ghost"}, func(id uuid.UUID) (uuid.UUID, error) {
		failedID = id
		return uuid.Nil, errors.New("accounts down")
	})
	if err == nil {
		t.Fatal("expected error")
	}
	if _, err := s.Garage(ctx, failedID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("garage left behind: %v", err)
	}
	if _, err := s.CreateGarage(ctx, GarageDetails{Name: "  "}, nil); !errors.Is(err, ErrInvalid) {
		t.Fatalf("empty name: %v", err)
	}
}

func TestStoreSettingsAudit(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	g := mustGarage(t, s, "G", uuid.New())
	manager := Actor{AccountID: uuid.New(), Name: "Mia Manager"}

	if _, err := s.SetIncomingTransfers(ctx, g.ID, true, manager); err != nil {
		t.Fatal(err)
	}
	entries, _ := s.SettingsAudit(ctx, g.ID, 10)
	if len(entries) != 0 {
		t.Fatalf("no-op change was logged: %+v", entries)
	}
	st, err := s.SetIncomingTransfers(ctx, g.ID, false, manager)
	if err != nil || st.IncomingTransfersEnabled || st.UpdatedBy != manager.AccountID {
		t.Fatalf("disable: %+v %v", st, err)
	}
	s.SetIncomingTransfers(ctx, g.ID, true, Actor{AccountID: uuid.New(), Name: "Otto Owner"})
	entries, _ = s.SettingsAudit(ctx, g.ID, 10)
	if len(entries) != 2 || entries[0].ChangedByName != "Otto Owner" || entries[0].NewValue != "true" ||
		entries[1].ChangedByName != "Mia Manager" || *entries[1].OldValue != "true" || entries[1].NewValue != "false" {
		t.Fatalf("audit: %+v", entries)
	}
	if _, err := s.SetIncomingTransfers(ctx, uuid.New(), false, manager); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown garage: %v", err)
	}
}

func TestStoreDevices(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	a, b := mustGarage(t, s, "A", uuid.New()), mustGarage(t, s, "B", uuid.New())
	tech := Actor{AccountID: uuid.New(), Name: "Tech"}

	d, err := s.AddDevice(ctx, a.ID, "client-1", "Bay 1 phone", "phone", tech)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddDevice(ctx, b.ID, "client-1", "Stolen", "phone", tech); !errors.Is(err, ErrDeviceInUse) {
		t.Fatalf("same client in two garages: %v", err)
	}
	if _, err := s.AddDevice(ctx, a.ID, "client-2", "X", "toaster", tech); !errors.Is(err, ErrInvalid) {
		t.Fatalf("bad kind: %v", err)
	}
	if _, err := s.Device(ctx, b.ID, d.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("other garage sees device: %v", err)
	}
	if _, err := s.RenameDevice(ctx, b.ID, d.ID, "mine now"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("other garage renames device: %v", err)
	}
	if d, err = s.RenameDevice(ctx, a.ID, d.ID, " Bay 2 phone "); err != nil || d.Label != "Bay 2 phone" {
		t.Fatalf("rename: %+v %v", d, err)
	}
	retired, err := s.RetireDevice(ctx, a.ID, d.ID, tech)
	if err != nil || retired.RetiredAt == nil || *retired.RetiredBy != tech.AccountID {
		t.Fatalf("retire: %+v %v", retired, err)
	}
	if again, _ := s.RetireDevice(ctx, a.ID, d.ID, Actor{AccountID: uuid.New()}); !again.RetiredAt.Equal(*retired.RetiredAt) {
		t.Fatal("second retire changed the record")
	}
	if _, err := s.RenameDevice(ctx, a.ID, d.ID, "x"); !errors.Is(err, ErrDeviceRetired) {
		t.Fatalf("rename retired: %v", err)
	}
	// Retiring frees the relay client for re-pairing, and history stays.
	if _, err := s.AddDevice(ctx, b.ID, "client-1", "B's phone", "phone", tech); err != nil {
		t.Fatalf("re-pair after retire: %v", err)
	}
	active, _ := s.Devices(ctx, a.ID, false)
	all, _ := s.Devices(ctx, a.ID, true)
	if len(active) != 0 || len(all) != 1 {
		t.Fatalf("active=%d all=%d", len(active), len(all))
	}
}

// ---- HTTP, with locally signed tokens ----

type localVerifier struct{ v *token.Verifier }

func (l localVerifier) Verify(_ context.Context, raw string) (token.Claims, error) {
	return l.v.Verify(raw)
}

type harness struct {
	t      *testing.T
	store  *Store
	srv    *httptest.Server
	signer *token.Signer
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	s := testStore(t)
	_, key, _ := ed25519.GenerateKey(rand.Reader)
	signer := token.NewSigner(key)
	server, err := NewServer(Config{Store: s, Verifier: localVerifier{token.NewVerifier(signer.Public())}, InternalToken: "internal-secret"})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(server.Handler())
	t.Cleanup(srv.Close)
	return &harness{t: t, store: s, srv: srv, signer: signer}
}

func (h *harness) token(garageID uuid.UUID, role string, rights ...string) string {
	now := time.Now()
	raw, err := h.signer.Sign(token.Claims{AccountID: uuid.NewString(), Name: role + " person", GarageID: garageID.String(), Role: role,
		Rights: rights, IssuedAt: now.Unix(), ExpiresAt: now.Add(time.Minute).Unix(), ID: uuid.NewString()})
	if err != nil {
		h.t.Fatal(err)
	}
	return raw
}

func do(t *testing.T, base, method, path, bearer string, body, out any) int {
	t.Helper()
	var buf bytes.Buffer
	if body != nil {
		json.NewEncoder(&buf).Encode(body)
	}
	req, _ := http.NewRequest(method, base+path, &buf)
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if out != nil {
		json.NewDecoder(resp.Body).Decode(out)
	}
	return resp.StatusCode
}

func TestHTTPGarageAndSettings(t *testing.T) {
	h := newHarness(t)
	g := mustGarage(t, h.store, "Bavaria Tuning", uuid.New())
	viewer := h.token(g.ID, "viewer", "vehicles.read")
	owner := h.token(g.ID, "owner", "garage.manage", "devices.pair")
	u := h.srv.URL

	if code := do(t, u, "GET", "/v1/garage", "", nil, nil); code != 401 {
		t.Fatalf("no token: %d", code)
	}
	var got Garage
	if code := do(t, u, "GET", "/v1/garage", viewer, nil, &got); code != 200 || got.Name != "Bavaria Tuning" {
		t.Fatalf("get: %d %+v", code, got)
	}
	if code := do(t, u, "PUT", "/v1/garage", viewer, GarageDetails{Name: "Hijacked"}, nil); code != 403 {
		t.Fatalf("viewer edits garage: %d", code)
	}
	if code := do(t, u, "PUT", "/v1/garage", owner, GarageDetails{Name: "Bavaria Tuning Ltd", Address: "1 Main St"}, &got); code != 200 || got.Address != "1 Main St" {
		t.Fatalf("update: %d %+v", code, got)
	}
	if code := do(t, u, "GET", "/v1/garage", h.token(uuid.New(), "owner", "garage.manage"), nil, nil); code != 404 {
		t.Fatalf("token for unknown garage: %d", code)
	}

	var st Settings
	if code := do(t, u, "GET", "/v1/garage/settings", viewer, nil, &st); code != 200 || !st.IncomingTransfersEnabled {
		t.Fatalf("settings: %d %+v", code, st)
	}
	if code := do(t, u, "PUT", "/v1/garage/settings", viewer, map[string]bool{"incoming_transfers_enabled": false}, nil); code != 403 {
		t.Fatalf("viewer disables transfers: %d", code)
	}
	if code := do(t, u, "PUT", "/v1/garage/settings", owner, map[string]any{}, nil); code != 400 {
		t.Fatalf("missing field: %d", code)
	}
	if code := do(t, u, "PUT", "/v1/garage/settings", owner, map[string]bool{"incoming_transfers_enabled": false}, &st); code != 200 || st.IncomingTransfersEnabled {
		t.Fatalf("disable: %d %+v", code, st)
	}
	var audit struct{ Entries []AuditEntry }
	if code := do(t, u, "GET", "/v1/garage/settings/audit", owner, nil, &audit); code != 200 || len(audit.Entries) != 1 || audit.Entries[0].ChangedByName != "owner person" {
		t.Fatalf("audit: %d %+v", code, audit)
	}
	if code := do(t, u, "GET", "/v1/garage/settings/audit", viewer, nil, nil); code != 403 {
		t.Fatalf("viewer reads audit: %d", code)
	}
}

func TestHTTPDevices(t *testing.T) {
	h := newHarness(t)
	a, b := mustGarage(t, h.store, "A", uuid.New()), mustGarage(t, h.store, "B", uuid.New())
	techA := h.token(a.ID, "technician", "vehicles.read")
	mgrA := h.token(a.ID, "manager", "devices.pair")
	mgrB := h.token(b.ID, "manager", "devices.pair")
	u := h.srv.URL

	if code := do(t, u, "POST", "/v1/garage/devices", techA, deviceRequest{"c1", "Phone", "phone"}, nil); code != 403 {
		t.Fatalf("technician pairs: %d", code)
	}
	var d Device
	if code := do(t, u, "POST", "/v1/garage/devices", mgrA, deviceRequest{"c1", "Phone", "phone"}, &d); code != 201 || d.GarageID != a.ID {
		t.Fatalf("pair: %d %+v", code, d)
	}
	var e errorBody
	if code := do(t, u, "POST", "/v1/garage/devices", mgrB, deviceRequest{"c1", "Phone", "phone"}, &e); code != 409 || e.Error != "device_in_use" {
		t.Fatalf("double pair: %d %+v", code, e)
	}
	var list struct{ Devices []Device }
	if code := do(t, u, "GET", "/v1/garage/devices", techA, nil, &list); code != 200 || len(list.Devices) != 1 {
		t.Fatalf("list: %d %+v", code, list)
	}
	do(t, u, "GET", "/v1/garage/devices", mgrB, nil, &list)
	if len(list.Devices) != 0 {
		t.Fatalf("garage B sees A's devices: %+v", list)
	}
	path := "/v1/garage/devices/" + d.ID.String()
	if code := do(t, u, "DELETE", path, mgrB, nil, nil); code != 404 {
		t.Fatalf("B retires A's device: %d", code)
	}
	if code := do(t, u, "PATCH", path, mgrA, renameRequest{"Bay 3"}, &d); code != 200 || d.Label != "Bay 3" {
		t.Fatalf("rename: %d %+v", code, d)
	}
	if code := do(t, u, "DELETE", path, mgrA, nil, &d); code != 200 || d.RetiredAt == nil {
		t.Fatalf("retire: %d %+v", code, d)
	}
	if code := do(t, u, "PATCH", path, mgrA, renameRequest{"x"}, nil); code != 409 {
		t.Fatalf("rename retired: %d", code)
	}
	if code := do(t, u, "PATCH", "/v1/garage/devices/not-a-uuid", mgrA, renameRequest{"x"}, nil); code != 404 {
		t.Fatalf("bad id: %d", code)
	}
}

func TestHTTPInternalSettings(t *testing.T) {
	s := testStore(t)
	g := mustGarage(t, s, "G", uuid.New())
	server, _ := NewServer(Config{Store: s, Verifier: localVerifier{token.NewVerifier()}, InternalToken: "internal-secret"})
	internal := httptest.NewServer(server.InternalHandler())
	defer internal.Close()
	public := httptest.NewServer(server.Handler())
	defer public.Close()
	path := "/internal/v1/garages/" + g.ID.String() + "/settings"

	if code := do(t, internal.URL, "GET", path, "wrong", nil, nil); code != 401 {
		t.Fatalf("wrong token: %d", code)
	}
	var st Settings
	if code := do(t, internal.URL, "GET", path, "internal-secret", nil, &st); code != 200 || !st.IncomingTransfersEnabled {
		t.Fatalf("settings: %d %+v", code, st)
	}
	if code := do(t, public.URL, "GET", path, "internal-secret", nil, nil); code != 404 {
		t.Fatalf("internal route on public port: %d", code)
	}
}

// TestWithAuthAndAccounts runs the real auth and accounts services next
// to garage: create a tuner at auth, create a garage (accounts makes the
// tuner its owner through the internal API), sign in at auth, exchange
// the session at accounts, and use the access token here, which garage
// verifies with the keys accounts publishes.
func TestWithAuthAndAccounts(t *testing.T) {
	garageStore := testStore(t)
	accountsPool := testPool(t)
	ctx := context.Background()

	authStore, err := auth.NewSQLiteStore(filepath.Join(t.TempDir(), "auth.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer authStore.Close()
	authSrv := httptest.NewServer(auth.NewServer("", auth.Config{Store: authStore}).Handler())
	defer authSrv.Close()
	tuner := uuid.New()
	if _, err := auth.CreateTunerWithPassword(ctx, authStore, tuner.String(), "otto", "a-long-password-1"); err != nil {
		t.Fatal(err)
	}

	if err := accounts.Migrate(ctx, accountsPool); err != nil {
		t.Fatal(err)
	}
	_, key, _ := ed25519.GenerateKey(rand.Reader)
	acct, err := accounts.NewServer(accounts.Config{Store: accounts.NewStore(accountsPool), Auth: accounts.NewAuthClient(authSrv.URL),
		Signer: token.NewSigner(key), InternalToken: "internal-secret"})
	if err != nil {
		t.Fatal(err)
	}
	acctPublic := httptest.NewServer(acct.Handler())
	defer acctPublic.Close()
	acctInternal := httptest.NewServer(acct.InternalHandler())
	defer acctInternal.Close()

	client := NewAccountsClient(acctInternal.URL, "internal-secret")
	g, err := garageStore.CreateGarage(ctx, GarageDetails{Name: "Bavaria Tuning"}, func(id uuid.UUID) (uuid.UUID, error) {
		return client.MakeOwner(ctx, id, tuner)
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.MakeOwner(ctx, g.ID, uuid.New()); err == nil || !strings.Contains(err.Error(), "already has members") {
		t.Fatalf("second owner bootstrap: %v", err)
	}
	if _, err := NewAccountsClient(acctInternal.URL, "wrong").MakeOwner(ctx, uuid.New(), tuner); err == nil {
		t.Fatal("wrong internal token accepted")
	}

	var session struct {
		SessionToken string `json:"session_token"`
	}
	if code := do(t, authSrv.URL, "POST", "/v1/login", "", map[string]string{"username": "otto", "password": "a-long-password-1"}, &session); code != 200 {
		t.Fatalf("auth login: %d", code)
	}
	var exchanged struct {
		AccessToken string    `json:"access_token"`
		GarageID    uuid.UUID `json:"garage_id"`
	}
	if code := do(t, acctPublic.URL, "POST", "/v1/tokens", session.SessionToken, nil, &exchanged); code != 200 || exchanged.GarageID != g.ID {
		t.Fatalf("exchange: %d %+v", code, exchanged)
	}

	garageServer, _ := NewServer(Config{Store: garageStore, Verifier: token.NewRemoteVerifier(acctPublic.URL + "/.well-known/jwks.json")})
	garagePublic := httptest.NewServer(garageServer.Handler())
	defer garagePublic.Close()
	if code := do(t, garagePublic.URL, "GET", "/v1/garage", session.SessionToken, nil, nil); code != 401 {
		t.Fatalf("garage accepted a raw auth session: %d", code)
	}
	if code := do(t, garagePublic.URL, "PUT", "/v1/garage/settings", exchanged.AccessToken, map[string]bool{"incoming_transfers_enabled": false}, nil); code != 200 {
		t.Fatalf("owner disables transfers: %d", code)
	}
	var audit struct{ Entries []AuditEntry }
	do(t, garagePublic.URL, "GET", "/v1/garage/settings/audit", exchanged.AccessToken, nil, &audit)
	if len(audit.Entries) != 1 || audit.Entries[0].ChangedByName != "otto" || audit.Entries[0].ChangedBy != tuner {
		t.Fatalf("audit: %+v", audit)
	}
}
