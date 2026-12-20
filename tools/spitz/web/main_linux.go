package main

import (
	"context"
	"io"
	"log"
	"net"
	"net/http"
	"syscall"
	"time"
)

// Restrict ingress to the main LAN bridge as well as its IPv4 address.
// Keep waiting during early boot. Never fall back to a wildcard listener.
func listen() net.Listener {
	lc := net.ListenConfig{Control: func(_, _ string, c syscall.RawConn) error {
		var socketErr error
		if err := c.Control(func(fd uintptr) {
			socketErr = syscall.SetsockoptString(int(fd), syscall.SOL_SOCKET, syscall.SO_BINDTODEVICE, "br-lan")
		}); err != nil {
			return err
		}
		return socketErr
	}}
	for {
		ln, err := lc.Listen(context.Background(), "tcp4", address)
		if err == nil {
			return ln
		}
		time.Sleep(10 * time.Second)
	}
}

func main() {
	assets, err := loadFiles()
	if err != nil {
		log.Fatal("Missing Rayhunter web files")
	}
	d := &dashboard{assets: assets, key: controlKey(), change: changeRecording, status: &monitor{}}
	ln := listen()
	d.status.sample(stateDir, uptime(), nil, d.key != nil)
	go func() {
		var signal *int
		var next time.Time
		for {
			if time.Now().After(next) {
				signal = readSignal()
				next = time.Now().Add(10 * time.Second)
			}
			d.status.sample(stateDir, uptime(), signal, d.key != nil)
			time.Sleep(2 * time.Second)
		}
	}()
	server := &http.Server{
		Handler: d, ReadHeaderTimeout: 4 * time.Second, ReadTimeout: 6 * time.Second,
		WriteTimeout: 10 * time.Second, IdleTimeout: 15 * time.Second, MaxHeaderBytes: 8192,
		ErrorLog: log.New(io.Discard, "", 0),
	}
	if err := server.Serve(ln); err != nil {
		log.Fatal("Rayhunter web stopped")
	}
}
