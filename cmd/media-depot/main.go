// Command media-depot finds legally downloadable audio and video and saves it
// for offline use.
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	_ "time/tzdata" // the container image has no time zone files

	"github.com/TheDudeCoder/NOMAD.MediaDepot/internal/auth"
	"github.com/TheDudeCoder/NOMAD.MediaDepot/internal/config"
	"github.com/TheDudeCoder/NOMAD.MediaDepot/internal/discovery"
	"github.com/TheDudeCoder/NOMAD.MediaDepot/internal/download"
	"github.com/TheDudeCoder/NOMAD.MediaDepot/internal/event"
	"github.com/TheDudeCoder/NOMAD.MediaDepot/internal/media"
	"github.com/TheDudeCoder/NOMAD.MediaDepot/internal/provider"
	"github.com/TheDudeCoder/NOMAD.MediaDepot/internal/provider/archive"
	"github.com/TheDudeCoder/NOMAD.MediaDepot/internal/provider/librivox"
	"github.com/TheDudeCoder/NOMAD.MediaDepot/internal/provider/loc"
	"github.com/TheDudeCoder/NOMAD.MediaDepot/internal/store"
	"github.com/TheDudeCoder/NOMAD.MediaDepot/internal/web"
)

// version is set by the release build.
var version = "dev"

func main() {
	var err error
	if len(os.Args) == 1 {
		err = run()
	} else if err = dropRoot(); err == nil { // "docker exec" starts commands as root too
		err = command()
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "media-depot:", err)
		os.Exit(1)
	}
}

func command() error {
	switch {
	case len(os.Args) == 2 && os.Args[1] == "healthcheck":
		return healthcheck()
	case len(os.Args) == 3 && os.Args[1] == "backup":
		return backup(os.Args[2])
	case len(os.Args) == 2 && os.Args[1] == "version":
		fmt.Println(version)
		return nil
	default:
		return errors.New("usage: media-depot [healthcheck | backup FILE | version]")
	}
}

func run() error {
	log := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	slog.SetDefault(log)
	cfg, err := config.Load(os.Getenv)
	if err != nil {
		return err
	}
	paths := append(media.Folders(cfg.MediaDir), cfg.ConfigDir, filepath.Join(cfg.ConfigDir, "backups"))
	database, _ := filepath.Glob(filepath.Join(cfg.ConfigDir, "mediadepot.db*")) // a restored backup may belong to root
	if err := dropRoot(append(paths, database...)...); err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	db, err := store.Open(ctx, cfg.ConfigDir)
	if err != nil {
		return err
	}
	defer db.Close()
	accounts, err := auth.New(db, cfg.SetupSecret, auth.DefaultCost)
	if err != nil {
		return err
	}
	if cfg.NoLogin {
		log.Warn("The login is off. Everyone who can reach this address can use Media Depot", "event", event.LoginOff)
	}
	id := cfg.DestinationID
	if id == "" {
		settings, err := db.Settings(ctx)
		if err != nil {
			return err
		}
		id = settings.DestinationID
	}
	drive := media.NewDrive(cfg.MediaDir, id)
	_ = drive.Check() // logs a problem

	// Content sources, in display order. Add new ones here.
	transport := provider.NewTransport()
	internetArchive := archive.New(transport)
	providers := []provider.Provider{
		internetArchive,
		librivox.New(transport, internetArchive),
		loc.New(transport),
	}
	var infos []provider.Info
	for _, p := range providers {
		infos = append(infos, p.Info())
	}

	downloads := download.NewManager(db, drive, providers, log)
	server := &web.Server{
		Config: cfg, Version: version, Store: db, Drive: drive, Auth: accounts,
		Discovery: discovery.New(providers), Downloads: downloads, AllProviders: infos, Log: log,
	}
	handler, err := server.Handler()
	if err != nil {
		return err
	}

	listener, err := net.Listen("tcp", cfg.Addr)
	if err != nil {
		return err
	}
	httpServer := &http.Server{
		Handler: handler, ErrorLog: slog.NewLogLogger(log.With("event", event.WebServer).Handler(), slog.LevelWarn),
		ReadHeaderTimeout: 10 * time.Second, ReadTimeout: 30 * time.Second, WriteTimeout: 2 * time.Minute, IdleTimeout: 2 * time.Minute,
		MaxHeaderBytes: 64 << 10,
	}
	var workers sync.WaitGroup
	workers.Go(func() { downloads.Run(ctx) })
	served := make(chan error, 1)
	go func() { served <- httpServer.Serve(listener) }()
	log.Info("Media Depot is ready", "event", event.Ready, "version", version, "address", listener.Addr().String())

	select {
	case err = <-served:
		stop()
	case <-ctx.Done():
		log.Info("Shutting down", "event", event.Stopping)
		// Docker waits 10 seconds by default before killing the process.
		shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err = httpServer.Shutdown(shutdown); errors.Is(err, context.DeadlineExceeded) {
			err = httpServer.Close()
		}
	}
	workers.Wait()
	return err
}

// healthcheck lets the container check itself without a shell or curl.
func healthcheck() error {
	addr := os.Getenv("MEDIA_DEPOT_ADDR")
	if addr == "" {
		addr = ":8080"
	}
	_, port, err := net.SplitHostPort(addr)
	if err != nil {
		return err
	}
	client := http.Client{Timeout: 4 * time.Second}
	resp, err := client.Get("http://127.0.0.1:" + port + "/health/live")
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("unhealthy: status %d", resp.StatusCode)
	}
	return nil
}

// backup writes a consistent copy of the database, also while the application runs.
func backup(file string) error {
	cfg, err := config.Load(os.Getenv)
	if err != nil {
		return err
	}
	db, err := store.Open(context.Background(), cfg.ConfigDir)
	if err != nil {
		return err
	}
	defer db.Close()
	return db.Backup(context.Background(), file)
}
