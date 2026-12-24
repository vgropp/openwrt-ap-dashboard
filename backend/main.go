package main

import (
	"flag"
	"log"
	"net"
	"os"
	"time"
)

var stationMap = make(map[string]*StationConfig)

func main() {
	cfgPath := flag.String("config", "../stations.yaml", "path to stations.yaml")
	flag.Parse()
	cfg, err := LoadConfig(*cfgPath)
	if err != nil {
		log.Fatalf("load config: %v", err)
	}

	// populate stationMap
	for i := range cfg.Stations {
		st := &cfg.Stations[i]
		stationMap[st.ID] = st
	}

	presence, err := NewPresenceTracker(cfg.MQTT, cfg.Presence, cfg.Stations, time.Duration(cfg.PollInterval)*time.Second)
	if err != nil {
		log.Fatalf("configure presence: %v", err)
	}
	go presence.Run()

	startPollers(cfg, presence)

	port := os.Getenv("BACKEND_PORT")
	if port == "" {
		port = "8189"
	}
	// BACKEND_READONLY_HOST adds a second listener, e.g. on Docker's bridge for other
	// containers, while the full API stays on BACKEND_HOST. It has only GET
	// /api/clients, unless BACKEND_API_TOKEN is set: then callers with that token can
	// also disconnect clients. Its port is BACKEND_READONLY_PORT (default: BACKEND_PORT).
	token, err := apiToken(os.Getenv)
	if err != nil {
		log.Fatalf("api token: %v", err)
	}
	roHost := os.Getenv("BACKEND_READONLY_HOST")
	if token != "" && roHost == "" {
		log.Fatal("BACKEND_API_TOKEN only applies to the listener of BACKEND_READONLY_HOST, which is not set")
	}
	if roHost != "" {
		roPort := os.Getenv("BACKEND_READONLY_PORT")
		if roPort == "" {
			roPort = port
		}
		go startClientHTTP(net.JoinHostPort(roHost, roPort), token)
	}

	// BACKEND_HOST limits the listener to one address, e.g. 127.0.0.1 behind a
	// local reverse proxy. Empty: all addresses.
	startHTTP(net.JoinHostPort(os.Getenv("BACKEND_HOST"), port))
}
