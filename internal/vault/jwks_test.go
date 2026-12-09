package vault

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/pem"
	"fmt"
	"math/big"
	"strings"
	"testing"
)

func TestJWKSToPEM(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	b64 := base64.RawURLEncoding.EncodeToString
	jwks := fmt.Sprintf(`{"keys":[{"kty":"RSA","kid":"a","alg":"RS256","use":"sig","n":%q,"e":%q}]}`,
		b64(key.N.Bytes()), b64(big.NewInt(int64(key.E)).Bytes()))
	out, err := JWKSToPEM(strings.NewReader(jwks))
	if err != nil {
		t.Fatal(err)
	}
	block, rest := pem.Decode([]byte(out))
	if block == nil || len(rest) != 0 {
		t.Fatalf("not one PEM block: %q", out)
	}
	pub, err := x509.ParsePKIXPublicKey(block.Bytes)
	if err != nil || !key.PublicKey.Equal(pub) {
		t.Fatalf("round trip: %v", err)
	}

	for name, in := range map[string]string{
		"not json": `x`,
		"no keys":  `{"keys":[]}`,
		"ec key":   `{"keys":[{"kty":"EC","kid":"b"}]}`,
		"bad n":    `{"keys":[{"kty":"RSA","kid":"c","n":"!!","e":"AQAB"}]}`,
	} {
		if _, err := JWKSToPEM(strings.NewReader(in)); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
}
