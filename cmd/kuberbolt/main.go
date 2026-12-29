package main

import (
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"

	"github.com/devlup-labs/kuberbolt/internal/config"
	"github.com/devlup-labs/kuberbolt/internal/identity"
	"golang.org/x/term"
)

func main() {
	if len(os.Args) < 2 {
		usage()
		os.Exit(2)
	}
	switch os.Args[1] {
	case "init":
		if err := runInit(os.Args[2:]); err != nil {
			fmt.Fprintf(os.Stderr, "error: %v\n", err)
			os.Exit(1)
		}
	default:
		usage()
		os.Exit(2)
	}
}

func usage() {
	fmt.Fprintln(os.Stderr, "usage: kuberbolt init [--data-dir <path>]")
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

	pass, err := readPassphrase()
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

func defaultDataDir() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".kuberbolt"), nil
}

func readPassphrase() (string, error) {
	if p := os.Getenv("KUBERBOLT_PASSPHRASE"); p != "" {
		return p, nil
	}
	fmt.Fprint(os.Stderr, "Enter passphrase to encrypt local Nostr keystore: ")
	b, err := term.ReadPassword(int(os.Stdin.Fd()))
	fmt.Fprintln(os.Stderr)
	if err != nil {
		return "", err
	}
	return string(b), nil
}
