// Command profile generates the private build overlay from a client profile.
package main

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"os"

	"github.com/ddy314/gomeet/internal/relay"
)

func main() {
	// Refuse server identity files and emit only the fields a client needs.
	var endpoint relay.Endpoint
	d := json.NewDecoder(os.Stdin)
	d.DisallowUnknownFields()
	if d.Decode(&endpoint) != nil || d.Decode(new(any)) != io.EOF {
		log.Fatal("expected a GoMeet client profile")
	}
	if _, err := endpoint.TLS(); err != nil {
		log.Fatal("invalid GoMeet client profile")
	}
	data, err := json.Marshal(endpoint)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Printf("package desktop\n\nconst bundledProfile = %q\n", base64.StdEncoding.EncodeToString(data))
}
