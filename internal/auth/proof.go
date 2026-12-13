package auth

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"encoding/base64"
	"encoding/json"
	"github.com/golang-jwt/jwt/v5"
	"math/big"
	"time"
)

type Key struct {
	Kty string `json:"kty"`
	Crv string `json:"crv"`
	X   string `json:"x"`
	Y   string `json:"y"`
}

func (k Key) public() (*ecdsa.PublicKey, error) {
	x, e := base64.RawURLEncoding.Strict().DecodeString(k.X)
	y, f := base64.RawURLEncoding.Strict().DecodeString(k.Y)
	if k.Kty != "EC" || k.Crv != "P-256" || len(x) != 32 || len(y) != 32 || e != nil || f != nil {
		return nil, Invalid
	}
	key := &ecdsa.PublicKey{Curve: elliptic.P256(), X: new(big.Int).SetBytes(x), Y: new(big.Int).SetBytes(y)}
	if !key.Curve.IsOnCurve(key.X, key.Y) {
		return nil, Invalid
	}
	return key, nil
}
func (k Key) encoded() string { b, _ := json.Marshal(k); return string(b) }
func proof(raw, stored, url string) (string, error) {
	var key Key
	if err := json.Unmarshal([]byte(stored), &key); err != nil {
		return "", err
	}
	pub, err := key.public()
	if err != nil {
		return "", err
	}
	c := jwt.MapClaims{}
	_, err = jwt.ParseWithClaims(raw, c, func(t *jwt.Token) (any, error) {
		hdr, _ := json.Marshal(t.Header["jwk"])
		var presented Key
		if json.Unmarshal(hdr, &presented) != nil || presented != key || t.Header["typ"] != "dpop+jwt" {
			return nil, BadProof
		}
		return pub, nil
	}, jwt.WithValidMethods([]string{"ES256"}))
	issued, e := c.GetIssuedAt()
	jti, _ := c["jti"].(string)
	if err != nil || e != nil || issued == nil || time.Since(issued.Time) > time.Minute || time.Until(issued.Time) > time.Minute || c["htm"] != "POST" || c["htu"] != url || len(jti) < 16 || len(jti) > 128 {
		return "", BadProof
	}
	return jti, nil
}
