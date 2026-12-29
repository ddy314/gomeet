// Command gomeet-server hosts private rooms on a single TCP/UDP port.
package main

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/x509"
	"encoding/json"
	"flag"
	"log"
	"os"
	"os/signal"
	"syscall"

	"github.com/ddy314/gomeet/internal/relay"
)

func main() {
	addr := flag.String("listen", "0.0.0.0:47891", "TCP and UDP listen address")
	file := flag.String("identity", "server.json", "private server identity file")
	initKey := flag.Bool("init", false, "create a new server identity without replacing an existing file")
	export := flag.String("client", "", "write a client profile for host:port to stdout and exit")
	flag.Parse()
	if *initKey {
		id, err := relay.NewIdentity()
		if err != nil {
			log.Fatal(err)
		}
		f, err := os.OpenFile(*file, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if err != nil {
			log.Fatal(err)
		}
		if err = json.NewEncoder(f).Encode(id); err != nil {
			log.Fatal(err)
		}
		if err = f.Close(); err != nil {
			log.Fatal(err)
		}
		return
	}
	data, err := os.ReadFile(*file)
	if err != nil {
		log.Fatal(err)
	}
	var id relay.Identity
	if json.Unmarshal(data, &id) != nil || len(id.Key) != ed25519.PrivateKeySize || len(id.Access) < 32 {
		log.Fatal("invalid identity")
	}
	leaf, err := x509.ParseCertificate(id.Certificate)
	if err != nil || !ed25519.PublicKey(id.Key[32:]).Equal(leaf.PublicKey) || !bytes.Equal(id.Key, ed25519.NewKeyFromSeed(id.Key[:32])) {
		log.Fatal("invalid key pair")
	}
	if *export != "" {
		profile := id.Client(*export)
		if _, err := profile.TLS(); err != nil {
			log.Fatal(err)
		}
		if err := json.NewEncoder(os.Stdout).Encode(profile); err != nil {
			log.Fatal(err)
		}
		return
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	srv, err := relay.Listen(*addr, id.TLS(), id.Access)
	if err != nil {
		log.Fatal(err)
	}
	log.Print("GoMeet relay ready")
	if err := srv.Serve(ctx); err != nil {
		log.Fatal(err)
	}
}
