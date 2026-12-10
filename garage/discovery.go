package garage

import (
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"strings"

	"github.com/google/uuid"
)

// DiscoveryVersion is the version of the /.well-known/freebeamer document.
const DiscoveryVersion = 1

// Services are the public URLs of this deployment's services, published
// at GET /.well-known/freebeamer so a desktop or phone needs only one
// address: the garage server's. Empty entries are left out.
type Services struct {
	Auth     string `json:"auth,omitempty"`
	Accounts string `json:"accounts,omitempty"`
	Garage   string `json:"garage,omitempty"`
	Vehicles string `json:"vehicles,omitempty"`
	Relay    string `json:"relay,omitempty"`
}

// Federation is this server's identity towards other garages' servers,
// for vehicle history transfers. The vehicles service holds the private
// key; this publishes the public half.
type Federation struct {
	// GarageID is the garage this deployment federates for: its name
	// and incoming-transfers setting are published.
	GarageID  uuid.UUID
	PublicKey ed25519.PublicKey
	// Endorsements of each new key by the one before, from key
	// rotations ("freebeamer-vehicles federation-key rotate"); peers
	// follow them from the key they pinned.
	Endorsements []Endorsement
}

// Endorsement is published as is; peers check its signature.
type Endorsement struct {
	KeyID     string `json:"key_id"`
	PublicKey string `json:"ed25519_public_key"`
	By        string `json:"by"`
	Signature string `json:"signature"`
}

// ParseEndorsements reads the comma-separated key_id:public_key:by:signature
// form "federation-key rotate" prints.
func ParseEndorsements(s string) ([]Endorsement, error) {
	var list []Endorsement
	for _, item := range strings.Split(s, ",") {
		if item = strings.TrimSpace(item); item == "" {
			continue
		}
		p := strings.Split(item, ":")
		if len(p) != 4 {
			return nil, fmt.Errorf("garage: endorsement %q is not key_id:public_key:by:signature", item)
		}
		pub, err := base64.StdEncoding.DecodeString(p[1])
		sig, serr := base64.StdEncoding.DecodeString(p[3])
		if err != nil || len(pub) != ed25519.PublicKeySize || KeyID(pub) != p[0] || serr != nil || len(sig) != ed25519.SignatureSize || len(p[2]) != 16 {
			return nil, fmt.Errorf("garage: endorsement of key %q is malformed", p[0])
		}
		list = append(list, Endorsement{KeyID: p[0], PublicKey: p[1], By: p[2], Signature: p[3]})
	}
	return list, nil
}

// KeyID names a server key: the first 16 hex digits of the SHA-256 of
// the raw public key, as the vehicles service derives it.
func KeyID(pub ed25519.PublicKey) string {
	sum := sha256.Sum256(pub)
	return hex.EncodeToString(sum[:8])
}

// Discovery is the /.well-known/freebeamer document. With federation on
// it also carries the server's identity.
type Discovery struct {
	Version  int      `json:"freebeamer"`
	Services Services `json:"services"`

	ServerURL     string         `json:"server_url,omitempty"`
	GarageName    string         `json:"garage_name,omitempty"`
	FederationAPI string         `json:"federation_api,omitempty"`
	Transfers     string         `json:"transfers,omitempty"` // accepting | disabled
	Keys          []DiscoveryKey `json:"keys,omitempty"`
	Endorsements  []Endorsement  `json:"endorsements,omitempty"`
}

type DiscoveryKey struct {
	ID        string `json:"id"`
	PublicKey string `json:"ed25519_public_key"`
}

func (f *Federation) validate(s Services) error {
	if f == nil {
		return nil
	}
	if f.GarageID == uuid.Nil || len(f.PublicKey) != ed25519.PublicKeySize {
		return errors.New("garage: federation needs a garage ID and a 32-byte Ed25519 public key")
	}
	if s.Garage == "" || s.Vehicles == "" {
		return errors.New("garage: federation needs the public garage and vehicles URLs")
	}
	return nil
}

// Validate checks every set URL is an absolute http(s) URL without
// credentials, query or fragment, and trims trailing slashes.
func (s *Services) Validate() error {
	for _, f := range []struct {
		name string
		v    *string
	}{{"auth", &s.Auth}, {"accounts", &s.Accounts}, {"garage", &s.Garage}, {"vehicles", &s.Vehicles}, {"relay", &s.Relay}} {
		*f.v = strings.TrimRight(strings.TrimSpace(*f.v), "/")
		if *f.v == "" {
			continue
		}
		u, err := url.Parse(*f.v)
		if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
			return fmt.Errorf("garage: public %s URL must be an absolute http(s) URL, got %q", f.name, *f.v)
		}
	}
	return nil
}

func (s *Server) discovery(w http.ResponseWriter, r *http.Request) {
	doc := Discovery{Version: DiscoveryVersion, Services: s.services}
	maxAge := 300
	if f := s.federation; f != nil {
		// Peers read whether transfers are accepted from here; keep it
		// fresh. The vehicles service enforces the setting regardless.
		maxAge = 60
		g, gerr := s.store.Garage(r.Context(), f.GarageID)
		st, serr := s.store.Settings(r.Context(), f.GarageID)
		if err := errors.Join(gerr, serr); err != nil {
			log.Printf("garage: discovery: federated garage: %v", err)
			w.Header().Set("Cache-Control", "no-store")
			writeError(w, http.StatusServiceUnavailable, "unavailable", "")
			return
		}
		doc.ServerURL, doc.GarageName, doc.FederationAPI = s.services.Garage, g.Name, s.services.Vehicles
		doc.Transfers = "disabled"
		if st.IncomingTransfersEnabled {
			doc.Transfers = "accepting"
		}
		doc.Keys = []DiscoveryKey{{ID: KeyID(f.PublicKey), PublicKey: base64.StdEncoding.EncodeToString(f.PublicKey)}}
		doc.Endorsements = f.Endorsements
	}
	w.Header().Set("Access-Control-Allow-Origin", "*")
	w.Header().Set("Cache-Control", fmt.Sprintf("public, max-age=%d", maxAge))
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(doc)
}
