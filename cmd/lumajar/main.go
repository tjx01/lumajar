package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/tjx01/lumajar/internal/config"
	"github.com/tjx01/lumajar/internal/db"
	"github.com/tjx01/lumajar/internal/server"
)

// Overridden at build time via -ldflags "-X main.version=v0.1.0 -X main.commit=<sha>".
var (
	version = "dev"
	commit  = ""
)

func formatVersion() string {
	v := strings.TrimSpace(version)
	if v == "" {
		v = "dev"
	}
	if c := strings.TrimSpace(commit); c != "" {
		return fmt.Sprintf("LumaJar %s (%s, immich-compat v%s)", v, c, config.Default().ServerVersion)
	}
	return fmt.Sprintf("LumaJar %s (immich-compat v%s)", v, config.Default().ServerVersion)
}

func main() {
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "version", "-version", "--version":
			fmt.Println(formatVersion())
			return
		case "init-admin":
			if err := runInitAdmin(os.Args[2:]); err != nil {
				fmt.Fprintf(os.Stderr, "init-admin failed: %v\n", err)
				os.Exit(1)
			}
			return
		}
	}
	if err := runServe(os.Args[1:], os.Stdout); err != nil {
		log.Fatalf("server failed: %v", err)
	}
}

func loadConfig(configPath string, explicit bool) (config.Config, error) {
	return config.Load(configPath, !explicit)
}

func runInitAdmin(args []string) error {
	fs := flag.NewFlagSet("init-admin", flag.ContinueOnError)
	configPath := fs.String("config", "config.json", "path to config JSON")
	email := fs.String("email", "", "admin email address")
	password := fs.String("password", "", "admin password")
	name := fs.String("name", "Admin", "admin display name")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if strings.TrimSpace(*email) == "" {
		return errors.New("--email is required")
	}
	if *password == "" {
		return errors.New("--password is required")
	}
	explicit := false
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "config" {
			explicit = true
		}
	})

	cfg, err := loadConfig(*configPath, explicit)
	if err != nil {
		return err
	}
	store, err := db.Open(cfg.DBPath())
	if err != nil {
		return err
	}
	defer store.Close()

	hash, err := server.HashPassword(*password)
	if err != nil {
		return fmt.Errorf("hash password: %w", err)
	}
	user, err := store.CreateUser(context.Background(), *email, *name, hash, true)
	if err != nil {
		return err
	}
	fmt.Printf("Admin created: id=%s email=%s\n", user.ID, user.Email)
	return nil
}

func runServe(args []string, out io.Writer) error {
	fs := flag.NewFlagSet("lumajar", flag.ContinueOnError)
	configPath := fs.String("config", "config.json", "path to config JSON")
	showVersion := fs.Bool("version", false, "print build version and exit")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *showVersion {
		_, err := fmt.Fprintln(out, formatVersion())
		return err
	}
	explicit := false
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "config" {
			explicit = true
		}
	})

	cfg, err := loadConfig(*configPath, explicit)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(cfg.DataDir, 0o755); err != nil {
		return fmt.Errorf("create data_dir: %w", err)
	}
	if err := os.MkdirAll(cfg.StorageDir, 0o755); err != nil {
		return fmt.Errorf("create storage_dir: %w", err)
	}

	store, err := db.Open(cfg.DBPath())
	if err != nil {
		return err
	}
	defer store.Close()

	srv, err := server.New(cfg, store, server.Options{})
	if err != nil {
		return err
	}
	defer srv.Close()
	httpServer := srv.NewHTTPServer()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	errCh := make(chan error, 1)
	go func() {
		log.Printf("LumaJar %s listening on %s (api=%s, db=%s, storage=%s)", version, cfg.Listen, cfg.ServerVersion, cfg.DBPath(), cfg.StorageDir)
		if err := httpServer.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
		close(errCh)
	}()

	select {
	case err := <-errCh:
		return err
	case <-ctx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		return httpServer.Shutdown(shutdownCtx)
	}
}
