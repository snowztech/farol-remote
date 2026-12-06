// The relay joins a Mac with the phones it paired, and passes bytes it cannot read.
// A room lives in memory for as long as someone is connected to it. All it keeps on disk is who may be notified.
package main

import (
	"log"
	"net/http"
	"os"
	"time"
)

func main() {
	// Go logs to stderr, which hosts like Railway show as errors. What the relay says is mostly that it is fine.
	log.SetOutput(os.Stdout)
	address := ":8080"
	if port := os.Getenv("PORT"); port != "" {
		address = ":" + port
	}
	push, err := newPushers()
	if err != nil {
		log.Fatal(err)
	}
	r := newRelay(push)
	// A file on a volume, so a phone's subscriptions outlive a deploy.
	// Without one they last until the relay restarts, and a phone saves them again the next time it connects.
	if path := os.Getenv("DB_PATH"); path != "" {
		// Relaying matters more than keeping subscriptions, so a file that will not open is no reason to stop.
		if subs, err := openSubscriptions(path); err != nil {
			log.Printf("subscriptions kept in memory: %v", err)
		} else {
			r.subs = subs
		}
	} else {
		log.Print("subscriptions kept in memory: set DB_PATH to a file on a volume to keep them across restarts")
	}
	go r.subs.prune(24 * time.Hour)
	go r.report(10 * time.Minute)
	log.Printf("farol relay on %s, notifications %s", address, map[bool]string{true: "on", false: "off"}[push != nil])
	// A client that opens a connection and never finishes asking is dropped, so it cannot hold a place for free.
	server := &http.Server{Addr: address, Handler: r.handler(), ReadHeaderTimeout: 10 * time.Second}
	log.Fatal(server.ListenAndServe())
}
