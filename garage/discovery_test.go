package garage

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/freebeamer/accounts/pkg/token"
	"github.com/google/uuid"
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

func TestKeyID(t *testing.T) {
	// Shared test vector with vehicles/federation.KeyID: both must name a
	// key the same way.
	if got := KeyID(make(ed25519.PublicKey, 32)); got != "66687aadf862bd77" {
		t.Fatalf("KeyID: %s", got)
	}
}

func TestFederatedDiscovery(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	g, err := s.CreateGarage(ctx, GarageDetails{Name: "Sofia Tuning"}, func(uuid.UUID) (uuid.UUID, error) { return uuid.New(), nil })
	if err != nil {
		t.Fatal(err)
	}
	pub, _, _ := ed25519.GenerateKey(rand.Reader)
	oldPub, oldKey, _ := ed25519.GenerateKey(rand.Reader)
	pubB64 := base64.StdEncoding.EncodeToString(pub)
	sig := ed25519.Sign(oldKey, []byte("freebeamer-key-endorsement-v1\n"+KeyID(pub)+"\n"+pubB64))
	endorsements, err := ParseEndorsements(" " + KeyID(pub) + ":" + pubB64 + ":" + KeyID(oldPub) + ":" + base64.StdEncoding.EncodeToString(sig) + " ,")
	if err != nil || len(endorsements) != 1 {
		t.Fatalf("endorsements: %v", err)
	}
	for _, bad := range []string{"x", KeyID(pub) + ":" + pubB64 + ":" + KeyID(oldPub), "0000000000000000:" + pubB64 + ":" + KeyID(oldPub) + ":" + base64.StdEncoding.EncodeToString(sig)} {
		if _, err := ParseEndorsements(bad); err == nil {
			t.Errorf("accepted endorsement %q", bad)
		}
	}
	services := Services{Garage: "https://shop.example.com", Vehicles: "https://shop.example.com/vehicles"}
	server, err := NewServer(Config{Store: s, Verifier: localVerifier{token.NewVerifier()}, Services: services,
		Federation: &Federation{GarageID: g.ID, PublicKey: pub, Endorsements: endorsements}})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(server.Handler())
	defer srv.Close()
	get := func() (Discovery, *http.Response) {
		resp, err := http.Get(srv.URL + "/.well-known/freebeamer")
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var d Discovery
		json.NewDecoder(resp.Body).Decode(&d)
		return d, resp
	}
	d, resp := get()
	if d.ServerURL != "https://shop.example.com" || d.GarageName != "Sofia Tuning" || d.FederationAPI != "https://shop.example.com/vehicles" ||
		d.Transfers != "accepting" || len(d.Keys) != 1 || d.Keys[0].ID != KeyID(pub) || d.Keys[0].PublicKey != base64.StdEncoding.EncodeToString(pub) ||
		len(d.Endorsements) != 1 || d.Endorsements[0] != endorsements[0] {
		t.Fatalf("document: %+v", d)
	}
	if resp.Header.Get("Cache-Control") != "public, max-age=60" {
		t.Fatalf("cache: %q", resp.Header.Get("Cache-Control"))
	}
	if _, err := s.SetIncomingTransfers(ctx, g.ID, false, Actor{AccountID: uuid.New(), Name: "Owner"}); err != nil {
		t.Fatal(err)
	}
	if d, _ := get(); d.Transfers != "disabled" {
		t.Fatalf("after turning transfers off: %q", d.Transfers)
	}

	// Federation needs the public garage and vehicles URLs, and a key.
	for _, bad := range []Config{
		{Store: s, Verifier: localVerifier{token.NewVerifier()}, Services: Services{Garage: services.Garage}, Federation: &Federation{GarageID: g.ID, PublicKey: pub}},
		{Store: s, Verifier: localVerifier{token.NewVerifier()}, Services: services, Federation: &Federation{GarageID: g.ID, PublicKey: pub[:5]}},
		{Store: s, Verifier: localVerifier{token.NewVerifier()}, Services: services, Federation: &Federation{PublicKey: pub}},
	} {
		if _, err := NewServer(bad); err == nil {
			t.Errorf("accepted %+v", bad.Federation)
		}
	}
}
