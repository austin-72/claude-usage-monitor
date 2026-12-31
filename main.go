package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"os"
	_ "time/tzdata" // reset times name a time zone; Windows has no zoneinfo files
)

func main() {
	tray := flag.Bool("tray", false, "start in the tray without opening the window")
	demo := flag.String("demo", "", "show invented data: safe, tight, over, out, new, signin or signedout")
	port := flag.Int("port", 0, "fixed local port, for testing")
	flag.Parse()

	if *demo != "" && os.Getenv("CUM_DATA_DIR") == "" {
		// The demo gets its own folder, so it can't disturb a real copy.
		os.Setenv("CUM_DATA_DIR", dataDir()+"-demo")
	}
	if err := os.MkdirAll(dataDir(), 0o700); err != nil {
		fatal(fmt.Errorf("can't create the data folder: %w", err))
	}
	log.SetFlags(log.LstdFlags)
	if *demo == "" && signalExisting() {
		return // already running: its window has been brought forward
	}
	a, err := newApp(*demo)
	if err != nil {
		fatal(err)
	}
	srv, err := startServer(a, *port)
	if err != nil {
		fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	go a.loop(ctx)
	runUI(a, srv.url(), *tray) // blocks until Quit
	cancel()
	a.chats.Shutdown()
}
