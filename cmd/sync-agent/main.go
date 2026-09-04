// Command sync-agent runs the local setup screen used to connect an ERPNext
// site to a local database, map tables and fields, and pull or push data.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"strconv"
	"syscall"
	"time"

	"github.com/savad/sync-agent/internal/config"
	"github.com/savad/sync-agent/internal/ui"
)

func main() {
	port := flag.Int("port", 0, "port for the local setup screen (defaults to the saved value)")
	noBrowser := flag.Bool("no-browser", false, "do not open the setup screen in a browser")
	flag.Parse()

	if err := run(*port, *noBrowser); err != nil {
		log.Fatalf("sync-agent: %v", err)
	}
}

func run(port int, noBrowser bool) error {
	store, err := config.NewStore()
	if err != nil {
		return err
	}
	agent, err := store.Agent()
	if err != nil {
		return err
	}
	if port == 0 {
		port = agent.UIPort
	}

	address := net.JoinHostPort("127.0.0.1", strconv.Itoa(port))
	listener, err := net.Listen("tcp", address)
	if err != nil {
		return fmt.Errorf("listen on %s: %w", address, err)
	}

	server := &http.Server{
		Handler:           ui.NewServer(store).Handler(),
		ReadHeaderTimeout: 15 * time.Second,
	}

	url := "http://" + address + "/"
	log.Printf("settings folder: %s", store.Dir())
	log.Printf("setup screen: %s", url)
	if !noBrowser {
		openBrowser(url)
	}

	errs := make(chan error, 1)
	go func() {
		if serveErr := server.Serve(listener); serveErr != nil && !errors.Is(serveErr, http.ErrServerClosed) {
			errs <- serveErr
			return
		}
		errs <- nil
	}()

	stop := make(chan os.Signal, 1)
	signal.Notify(stop, os.Interrupt, syscall.SIGTERM)
	select {
	case serveErr := <-errs:
		return serveErr
	case <-stop:
		log.Print("shutting down")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	return server.Shutdown(ctx)
}

// openBrowser asks Windows to open the setup screen in the default browser.
func openBrowser(url string) {
	cmd := exec.Command("rundll32", "url.dll,FileProtocolHandler", url)
	if err := cmd.Start(); err != nil {
		log.Printf("could not open a browser, visit %s manually", url)
		return
	}
	go func() {
		_ = cmd.Wait()
	}()
}
