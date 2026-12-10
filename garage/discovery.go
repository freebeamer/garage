package garage

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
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

// Discovery is the /.well-known/freebeamer document. Phase 7 adds the
// server's federation identity to it.
type Discovery struct {
	Version  int      `json:"freebeamer"`
	Services Services `json:"services"`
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
	w.Header().Set("Access-Control-Allow-Origin", "*")
	w.Header().Set("Cache-Control", "public, max-age=300")
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(Discovery{Version: DiscoveryVersion, Services: s.services})
}
