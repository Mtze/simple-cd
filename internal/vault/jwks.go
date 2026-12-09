package vault

import (
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"math/big"
)

// JWKSToPEM turns a cluster's service account key set (kubectl get --raw
// /openid/v1/jwks) into the PEM keys a Vault JWT auth mount takes.
func JWKSToPEM(r io.Reader) (string, error) {
	var set struct {
		Keys []struct {
			Kty, Kid, N, E string
		}
	}
	if err := json.NewDecoder(r).Decode(&set); err != nil {
		return "", fmt.Errorf("read the key set: %w", err)
	}
	var out []byte
	for _, k := range set.Keys {
		if k.Kty != "RSA" {
			return "", fmt.Errorf("key %q is %s; only RSA keys are supported", k.Kid, k.Kty)
		}
		n, err1 := base64.RawURLEncoding.DecodeString(k.N)
		e, err2 := base64.RawURLEncoding.DecodeString(k.E)
		if err1 != nil || err2 != nil || len(n) == 0 || len(e) == 0 || len(e) > 4 {
			return "", fmt.Errorf("key %q has an invalid modulus or exponent", k.Kid)
		}
		der, err := x509.MarshalPKIXPublicKey(&rsa.PublicKey{N: new(big.Int).SetBytes(n), E: int(new(big.Int).SetBytes(e).Int64())})
		if err != nil {
			return "", err
		}
		out = append(out, pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der})...)
	}
	if len(out) == 0 {
		return "", errors.New("the key set has no keys")
	}
	return string(out), nil
}
