package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/devlup-labs/kuberbolt/internal/config"
	"github.com/devlup-labs/kuberbolt/internal/identity"
	"github.com/devlup-labs/kuberbolt/internal/nostr"
	"github.com/devlup-labs/kuberbolt/internal/scoring"
	"golang.org/x/term"
)

func main() {
	if len(os.Args) < 2 {
		usage()
		os.Exit(2)
	}
	var err error
	switch os.Args[1] {
	case "init":
		err = runInit(os.Args[2:])
	case "register":
		err = runRegister(os.Args[2:])
	case "search":
		err = runSearch(os.Args[2:])
	default:
		usage()
		os.Exit(2)
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		os.Exit(1)
	}
}

func usage() {
	fmt.Fprintln(os.Stderr, "usage: kuberbolt <init|register|search> [flags]")
}

func runInit(args []string) error {
	fs := flag.NewFlagSet("init", flag.ContinueOnError)
	defaultDir, err := defaultDataDir()
	if err != nil {
		return err
	}
	dataDir := fs.String("data-dir", defaultDir, "directory for local keystore, config, and ledger")
	if err := fs.Parse(args); err != nil {
		return err
	}

	idPath := filepath.Join(*dataDir, "identity.enc")
	if _, err := os.Stat(idPath); err == nil {
		return fmt.Errorf("keystore already exists at %s (refusing to overwrite)", idPath)
	}

	pass, err := readPassphrase("Enter passphrase to encrypt local Nostr keystore: ")
	if err != nil {
		return err
	}
	if pass == "" {
		return errors.New("passphrase must not be empty")
	}

	id, err := identity.Generate()
	if err != nil {
		return err
	}
	defer id.Zero()

	if err := id.SaveEncrypted(idPath, pass); err != nil {
		return err
	}

	cfgPath := filepath.Join(*dataDir, "config.json")
	if _, err := os.Stat(cfgPath); errors.Is(err, os.ErrNotExist) {
		if err := config.Save(cfgPath, config.Default(*dataDir)); err != nil {
			return err
		}
	}

	fmt.Printf("Initialized Kuberbolt pod in %s\n", *dataDir)
	fmt.Printf("Public key (hex): %s\n", id.PubKeyHex())
	fmt.Printf("Keystore: %s (encrypted, mode 0600)\n", idPath)
	fmt.Printf("Config:   %s\n", cfgPath)
	fmt.Println("Next: verify or set up your LND regtest wallet, then run `kuberbolt register`.")
	return nil
}

func runRegister(args []string) error {
	fs := flag.NewFlagSet("register", flag.ContinueOnError)
	defaultDir, err := defaultDataDir()
	if err != nil {
		return err
	}
	dataDir := fs.String("data-dir", defaultDir, "pod data directory")
	role := fs.String("role", "client", "pod role: client or merchant")
	name := fs.String("name", "", "display name for kind:0 profile")
	about := fs.String("about", "", "short description for kind:0 profile")
	category := fs.String("category", "", "service category tag (required for merchant)")
	serviceName := fs.String("service", "", "service name (required for merchant)")
	serviceDesc := fs.String("service-desc", "", "service description")
	priceSats := fs.Int64("price", 0, "price in sats (required for merchant)")
	priceUnit := fs.String("price-unit", "per_request", "per_request, per_minute, or flat")
	relaysFlag := fs.String("relays", "", "comma-separated relay URLs (overrides config.json)")
	if err := fs.Parse(args); err != nil {
		return err
	}

	if *name == "" {
		return errors.New("--name is required")
	}
	if *role != "client" && *role != "merchant" {
		return errors.New("--role must be client or merchant")
	}
	if *role == "merchant" && (*category == "" || *serviceName == "" || *priceSats <= 0) {
		return errors.New("merchant role requires --category, --service, and --price > 0")
	}

	cfg, err := config.Load(filepath.Join(*dataDir, "config.json"))
	if err != nil {
		return fmt.Errorf("load config (did you run `kuberbolt init`?): %w", err)
	}
	relays := cfg.Relays
	if *relaysFlag != "" {
		relays = strings.Split(*relaysFlag, ",")
		for i := range relays {
			relays[i] = strings.TrimSpace(relays[i])
		}
	}

	pass, err := readPassphrase("Enter keystore passphrase: ")
	if err != nil {
		return err
	}
	id, err := identity.LoadEncrypted(filepath.Join(*dataDir, "identity.enc"), pass)
	if err != nil {
		return err
	}
	defer id.Zero()

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	client := nostr.NewClient(relays)

	profEv, err := nostr.PublishProfile(ctx, client, id, nostr.Profile{
		Name:  *name,
		About: *about,
	})
	if err != nil {
		return fmt.Errorf("publish profile: %w", err)
	}
	fmt.Printf("Registered pubkey: %s\n", id.PubKeyHex())
	fmt.Printf("Profile kind:0 event: %s\n", profEv.ID)

	if *role == "merchant" {
		listEv, err := nostr.PublishListing(ctx, client, id, nostr.ServiceListing{
			ServiceName:        *serviceName,
			ServiceDescription: *serviceDesc,
			Category:           *category,
			PriceSats:          *priceSats,
			PriceUnit:          *priceUnit,
		})
		if err != nil {
			return fmt.Errorf("publish service listing: %w", err)
		}
		fmt.Printf("Listing kind:31990 event: %s\n", listEv.ID)
	}
	return nil
}

func runSearch(args []string) error {
	fs := flag.NewFlagSet("search", flag.ContinueOnError)
	defaultDir, err := defaultDataDir()
	if err != nil {
		return err
	}
	dataDir := fs.String("data-dir", defaultDir, "pod data directory")
	category := fs.String("category", "", "capability category to search for")
	maxPrice := fs.Int64("max-price", 0, "maximum price in sats (0 = no cap)")
	limit := fs.Int("limit", 25, "maximum number of listings to fetch")
	relaysFlag := fs.String("relays", "", "comma-separated relay URLs (overrides config.json)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *category == "" {
		return errors.New("--category is required")
	}

	relays := []string{"ws://127.0.0.1:7777"}
	if cfg, err := config.Load(filepath.Join(*dataDir, "config.json")); err == nil && len(cfg.Relays) > 0 {
		relays = cfg.Relays
	}
	if *relaysFlag != "" {
		relays = splitCSV(*relaysFlag)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	providers, err := nostr.DiscoverProviders(ctx, nostr.NewClient(relays), *category, *maxPrice, *limit)
	if err != nil {
		return err
	}
	ranked := scoring.Rank(providers, scoring.Options{MaxPriceSats: *maxPrice})
	if len(ranked) == 0 {
		fmt.Println("No matching providers found.")
		return nil
	}
	for i, r := range ranked {
		name := r.Provider.Profile.Name
		if name == "" {
			name = "(unnamed)"
		}
		fmt.Printf("%d. [score %.4f] %s — %s (%d sats/%s, rating %.2f from %d reviews)\n   pubkey: %s\n",
			i+1, r.Score, name, r.Provider.Listing.ServiceName, r.Provider.Listing.PriceSats,
			r.Provider.Listing.PriceUnit, r.AvgRating, r.ReviewCount, r.Provider.PubKey)
	}
	return nil
}

func splitCSV(s string) []string {
	parts := strings.Split(s, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if t := strings.TrimSpace(p); t != "" {
			out = append(out, t)
		}
	}
	return out
}

func defaultDataDir() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".kuberbolt"), nil
}

func readPassphrase(prompt string) (string, error) {
	if p := os.Getenv("KUBERBOLT_PASSPHRASE"); p != "" {
		return p, nil
	}
	fmt.Fprint(os.Stderr, prompt)
	b, err := term.ReadPassword(int(os.Stdin.Fd()))
	fmt.Fprintln(os.Stderr)
	if err != nil {
		return "", err
	}
	return string(b), nil
}
