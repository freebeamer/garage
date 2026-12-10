package garage

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/freebeamer/accounts/pkg/token"
)

func TestDiscovery(t *testing.T) {
	// No database needed: the document is configuration only.
	server, err := NewServer(Config{Store: &Store{}, Verifier: localVerifier{token.NewVerifier()}, Services: Services{
		Auth: "https://shop.example.com/auth/", Accounts: " https://shop.example.com:8096", Vehicles: "https://shop.example.com/vehicles",
	}})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(server.Handler())
	defer srv.Close()
	resp, err := http.Get(srv.URL + "/.well-known/freebeamer")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var raw map[string]any
	json.NewDecoder(resp.Body).Decode(&raw)
	services, _ := raw["services"].(map[string]any)
	if resp.StatusCode != 200 || raw["freebeamer"] != float64(1) || services["auth"] != "https://shop.example.com/auth" ||
		services["accounts"] != "https://shop.example.com:8096" || services["vehicles"] != "https://shop.example.com/vehicles" {
		t.Fatalf("document: %d %v", resp.StatusCode, raw)
	}
	if _, ok := services["relay"]; ok {
		t.Fatal("unset services must be left out")
	}
	if resp.Header.Get("Cache-Control") != "public, max-age=300" {
		t.Fatalf("cache: %q", resp.Header.Get("Cache-Control"))
	}

	for _, bad := range []string{"shop.example.com", "ftp://shop.example.com", "https://user:pw@shop.example.com", "https://shop.example.com/?x=1", "https://"} {
		if _, err := NewServer(Config{Store: &Store{}, Verifier: localVerifier{token.NewVerifier()}, Services: Services{Relay: bad}}); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
}
