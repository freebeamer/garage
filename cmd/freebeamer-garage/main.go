package main

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"github.com/freebeamer/accounts/pkg/token"
	"github.com/freebeamer/garage/garage"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

func main() {
	if err := run(os.Args[1:], os.Stdout, os.Stderr); err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}

const usage = `freebeamer-garage: FreeBeamer garages, settings and paired devices

Usage:
  freebeamer-garage serve [--addr HOST:PORT] [--internal-addr HOST:PORT] [--database-url URL]
                          [--accounts-jwks-url URL] [--internal-token TOKEN]
                          [--public-auth-url URL] [--public-accounts-url URL] [--public-garage-url URL]
                          [--public-vehicles-url URL] [--public-relay-url URL]
                          [--federation-public-key BASE64 --federation-garage-id ID]
  freebeamer-garage migrate [--database-url URL]
  freebeamer-garage garage create --name NAME --owner-id TUNER_ID [--address TEXT] [--phone TEXT]
                                  [--database-url URL] [--accounts-internal-url URL] [--internal-token TOKEN]

garage create makes the person with --owner-id (their auth tuner ID, printed
by freebeamer-auth tuner create) the garage's first owner, through the
accounts service's internal API.

--database-url defaults to $FREEBEAMER_GARAGE_DATABASE_URL.
--internal-token defaults to $FREEBEAMER_INTERNAL_TOKEN.
--accounts-jwks-url defaults to $FREEBEAMER_ACCOUNTS_JWKS_URL, then http://freebeamer-accounts:8080/.well-known/jwks.json.
--public-*-url default to $FREEBEAMER_PUBLIC_AUTH_URL, …_ACCOUNTS_URL, …_GARAGE_URL,
…_VEHICLES_URL and …_RELAY_URL. They are published at GET /.well-known/freebeamer
so the desktop and phone apps need only this server's address.
--accounts-internal-url defaults to $FREEBEAMER_ACCOUNTS_INTERNAL_URL, then http://freebeamer-accounts:8081.
--federation-public-key ($FREEBEAMER_FEDERATION_PUBLIC_KEY, as printed by
freebeamer-vehicles federation-key create) and --federation-garage-id
($FREEBEAMER_FEDERATION_GARAGE_ID) publish this server's identity for vehicle
history transfers with other garages; they need --public-garage-url and
--public-vehicles-url. --federation-key-endorsements ($FREEBEAMER_FEDERATION_KEY_ENDORSEMENTS)
lists the endorsements "freebeamer-vehicles federation-key rotate" printed, comma-separated,
so other servers follow key rotations on their own.
`

func run(args []string, stdout, stderr io.Writer) error {
	if len(args) >= 2 && args[0] == "garage" && args[1] == "create" {
		return createGarage(args[2:], stdout, stderr)
	}
	if len(args) == 0 {
		return errors.New(strings.TrimSpace(usage))
	}
	switch args[0] {
	case "serve":
		return serve(args[1:], stdout, stderr)
	case "migrate":
		return migrate(args[1:], stdout, stderr)
	case "help", "-h", "--help":
		fmt.Fprint(stdout, usage)
		return nil
	}
	return errors.New(strings.TrimSpace(usage))
}

func envOr(name, fallback string) string {
	if v := os.Getenv(name); v != "" {
		return v
	}
	return fallback
}

func openStore(ctx context.Context, url string) (*pgxpool.Pool, *garage.Store, error) {
	if url == "" {
		return nil, nil, errors.New("--database-url or $FREEBEAMER_GARAGE_DATABASE_URL is required")
	}
	pool, err := pgxpool.New(ctx, url)
	if err != nil {
		return nil, nil, err
	}
	if err := garage.Migrate(ctx, pool); err != nil {
		pool.Close()
		return nil, nil, err
	}
	return pool, garage.NewStore(pool), nil
}

func serve(args []string, stdout, stderr io.Writer) error {
	set := flag.NewFlagSet("serve", flag.ContinueOnError)
	set.SetOutput(stderr)
	addr := set.String("addr", ":8080", "address to listen on")
	internalAddr := set.String("internal-addr", ":8081", "address for the service-to-service API (never publish it)")
	dbURL := set.String("database-url", os.Getenv("FREEBEAMER_GARAGE_DATABASE_URL"), "PostgreSQL connection URL")
	jwksURL := set.String("accounts-jwks-url", envOr("FREEBEAMER_ACCOUNTS_JWKS_URL", "http://freebeamer-accounts:8080/.well-known/jwks.json"), "accounts public keys")
	internalToken := set.String("internal-token", os.Getenv("FREEBEAMER_INTERNAL_TOKEN"), "shared secret for the service-to-service API")
	services := garage.Services{
		Auth:     os.Getenv("FREEBEAMER_PUBLIC_AUTH_URL"),
		Accounts: os.Getenv("FREEBEAMER_PUBLIC_ACCOUNTS_URL"),
		Garage:   os.Getenv("FREEBEAMER_PUBLIC_GARAGE_URL"),
		Vehicles: os.Getenv("FREEBEAMER_PUBLIC_VEHICLES_URL"),
		Relay:    os.Getenv("FREEBEAMER_PUBLIC_RELAY_URL"),
	}
	set.StringVar(&services.Auth, "public-auth-url", services.Auth, "public URL of auth, for /.well-known/freebeamer")
	set.StringVar(&services.Accounts, "public-accounts-url", services.Accounts, "public URL of accounts")
	set.StringVar(&services.Garage, "public-garage-url", services.Garage, "public URL of this service")
	set.StringVar(&services.Vehicles, "public-vehicles-url", services.Vehicles, "public URL of vehicles")
	set.StringVar(&services.Relay, "public-relay-url", services.Relay, "public URL of the relay")
	fedKey := set.String("federation-public-key", os.Getenv("FREEBEAMER_FEDERATION_PUBLIC_KEY"), "server key for history transfers (base64)")
	fedGarage := set.String("federation-garage-id", os.Getenv("FREEBEAMER_FEDERATION_GARAGE_ID"), "the garage this server federates for")
	fedEndorsements := set.String("federation-key-endorsements", os.Getenv("FREEBEAMER_FEDERATION_KEY_ENDORSEMENTS"), "key rotation endorsements, comma-separated")
	if err := set.Parse(args); err != nil {
		return err
	}
	var federation *garage.Federation
	if *fedKey != "" || *fedGarage != "" {
		pub, kerr := base64.StdEncoding.DecodeString(strings.TrimSpace(*fedKey))
		gid, gerr := uuid.Parse(*fedGarage)
		if kerr != nil || len(pub) != ed25519.PublicKeySize || gerr != nil {
			return errors.New("--federation-public-key (a base64 Ed25519 public key) and --federation-garage-id go together")
		}
		endorsements, err := garage.ParseEndorsements(*fedEndorsements)
		if err != nil {
			return err
		}
		federation = &garage.Federation{GarageID: gid, PublicKey: pub, Endorsements: endorsements}
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	pool, store, err := openStore(ctx, *dbURL)
	if err != nil {
		return err
	}
	defer pool.Close()
	server, err := garage.NewServer(garage.Config{Store: store, Verifier: token.NewRemoteVerifier(*jwksURL), InternalToken: *internalToken, Services: services, Federation: federation})
	if err != nil {
		return err
	}
	fmt.Fprintf(stdout, "freebeamer-garage: listening on %s (tokens from %s)\n", *addr, *jwksURL)
	if federation != nil {
		fmt.Fprintf(stdout, "freebeamer-garage: publishing federation key %s for garage %s\n", garage.KeyID(federation.PublicKey), federation.GarageID)
	}
	if *internalToken != "" {
		fmt.Fprintf(stdout, "freebeamer-garage: internal API on %s\n", *internalAddr)
	}
	if err := server.Serve(ctx, *addr, *internalAddr); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

func migrate(args []string, stdout, stderr io.Writer) error {
	set := flag.NewFlagSet("migrate", flag.ContinueOnError)
	set.SetOutput(stderr)
	dbURL := set.String("database-url", os.Getenv("FREEBEAMER_GARAGE_DATABASE_URL"), "PostgreSQL connection URL")
	if err := set.Parse(args); err != nil {
		return err
	}
	pool, _, err := openStore(context.Background(), *dbURL)
	if err != nil {
		return err
	}
	pool.Close()
	fmt.Fprintln(stdout, "freebeamer-garage: schema up to date")
	return nil
}

func createGarage(args []string, stdout, stderr io.Writer) error {
	set := flag.NewFlagSet("garage create", flag.ContinueOnError)
	set.SetOutput(stderr)
	name := set.String("name", "", "garage name")
	ownerID := set.String("owner-id", "", "auth tuner ID of the person who will own the garage")
	address := set.String("address", "", "postal address")
	phone := set.String("phone", "", "phone number")
	dbURL := set.String("database-url", os.Getenv("FREEBEAMER_GARAGE_DATABASE_URL"), "PostgreSQL connection URL")
	accountsURL := set.String("accounts-internal-url", envOr("FREEBEAMER_ACCOUNTS_INTERNAL_URL", "http://freebeamer-accounts:8081"), "accounts internal API")
	internalToken := set.String("internal-token", os.Getenv("FREEBEAMER_INTERNAL_TOKEN"), "shared secret for the service-to-service API")
	if err := set.Parse(args); err != nil {
		return err
	}
	owner, err := uuid.Parse(*ownerID)
	if err != nil {
		return fmt.Errorf("garage create: --owner-id must be the owner's auth tuner ID: %w", err)
	}
	if *internalToken == "" {
		return errors.New("garage create: --internal-token or $FREEBEAMER_INTERNAL_TOKEN is required")
	}
	ctx := context.Background()
	pool, store, err := openStore(ctx, *dbURL)
	if err != nil {
		return err
	}
	defer pool.Close()
	accounts := garage.NewAccountsClient(*accountsURL, *internalToken)
	g, err := store.CreateGarage(ctx, garage.GarageDetails{Name: *name, Address: *address, Phone: *phone}, func(id uuid.UUID) (uuid.UUID, error) {
		return accounts.MakeOwner(ctx, id, owner)
	})
	if err != nil {
		return err
	}
	fmt.Fprintf(stdout, "created garage %s (%s); tuner %s is its owner\n", g.ID, g.Name, owner)
	return nil
}
