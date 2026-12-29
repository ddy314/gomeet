package relay

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"math/big"
	"time"
)

// Identity stays on the server. Only the public certificate and the shared
// meeting access key are included in a privately distributed client.
type Identity struct {
	Certificate []byte
	Key         []byte
	Access      string
}

func NewIdentity() (Identity, error) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return Identity{}, err
	}
	now := time.Now()
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), NotBefore: now.Add(-24 * time.Hour), NotAfter: now.AddDate(5, 0, 0), DNSNames: []string{"gomeet.invalid"}, KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, pub, priv)
	if err != nil {
		return Identity{}, err
	}
	return Identity{Certificate: der, Key: priv, Access: rand.Text() + rand.Text()}, nil
}

func (i Identity) TLS() tls.Certificate {
	return tls.Certificate{Certificate: [][]byte{i.Certificate}, PrivateKey: ed25519.PrivateKey(i.Key)}
}
func (i Identity) Client(address string) Endpoint {
	return Endpoint{Address: address, Certificate: base64.StdEncoding.EncodeToString(i.Certificate), Access: i.Access}
}
