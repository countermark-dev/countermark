// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package snowflake

import (
	"context"
	"crypto"
	"crypto/aes"
	"crypto/cipher"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha1" // #nosec G505 -- only as the PBKDF2 function older encrypted key files name
	"crypto/sha256"
	"crypto/sha512"
	"crypto/x509"
	"encoding/asn1"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"hash"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"
)

// Account reads an account identifier or URL, as people copy it, and
// returns the URL to call and the account as a key-pair JWT names it.
//
// The preferred identifier is orgname-account_name. A legacy locator may
// carry a region (xy12345.us-east-2.aws); the JWT then uses the locator
// alone, as the key-pair docs say.
func Account(s string) (host, jwtAccount string) {
	s = strings.TrimSpace(s)
	if s == "" {
		return "", ""
	}
	if strings.Contains(s, "://") {
		u, err := url.Parse(s)
		if err != nil || u.Host == "" {
			return strings.TrimRight(s, "/"), ""
		}
		host = u.Scheme + "://" + u.Host
		name := u.Hostname()
		for _, d := range []string{".snowflakecomputing.com", ".snowflakecomputing.cn"} {
			if strings.HasSuffix(name, d) {
				return host, jwtName(strings.TrimSuffix(name, d))
			}
		}
		return host, ""
	}
	domain := ".snowflakecomputing.com"
	for _, d := range []string{".snowflakecomputing.com", ".snowflakecomputing.cn"} {
		if strings.HasSuffix(s, d) {
			s, domain = strings.TrimSuffix(s, d), d
		}
	}
	// orgname.account_name is the SQL form; URLs use a hyphen.
	if parts := strings.Split(s, "."); len(parts) == 2 && !strings.ContainsAny(parts[1], "0123456789") && !cloud(parts[1]) {
		s = parts[0] + "-" + parts[1]
	}
	// Underscores are fine in account names but not in host names.
	return "https://" + strings.ReplaceAll(s, "_", "-") + domain, jwtName(s)
}

func cloud(s string) bool {
	switch strings.ToLower(s) {
	case "aws", "gcp", "azure", "global":
		return true
	}
	return false
}

// jwtName is the account part of a key-pair JWT: upper case, without a
// locator's region.
func jwtName(s string) string {
	s = strings.ToUpper(s)
	if strings.HasSuffix(s, ".GLOBAL") {
		if i := strings.Index(s, "-"); i > 0 {
			return s[:i]
		}
	}
	if i := strings.Index(s, "."); i > 0 {
		return s[:i]
	}
	return s
}

// StaticToken is a programmatic access token or an OAuth access token.
type StaticToken struct {
	Value string
	Kind  string // TypePAT or TypeOAuth
}

// Token returns the token.
func (t StaticToken) Token(context.Context) (string, string, error) { return t.Value, t.Kind, nil }

// KeyPair signs short-lived JWTs with the user's private key.
type KeyPair struct {
	Account string // as jwtName gives it
	User    string
	Key     *rsa.PrivateKey
	// Now is the clock; tests replace it.
	Now func() time.Time

	mu      sync.Mutex
	token   string
	expires time.Time
}

// Lifetime is how long a JWT is valid. Snowflake takes at most an hour.
const Lifetime = 59 * time.Minute

// Fingerprint is the public key's SHA-256 fingerprint as Snowflake shows it
// in DESC USER: SHA256:base64.
func Fingerprint(pub *rsa.PublicKey) (string, error) {
	der, err := x509.MarshalPKIXPublicKey(pub)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(der)
	return "SHA256:" + base64.StdEncoding.EncodeToString(sum[:]), nil
}

// Token returns a JWT, making a new one ten minutes before the last expires.
func (k *KeyPair) Token(context.Context) (string, string, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	now := time.Now
	if k.Now != nil {
		now = k.Now
	}
	t := now().UTC()
	if k.token != "" && t.Add(10*time.Minute).Before(k.expires) {
		return k.token, TypeKeyPair, nil
	}
	if k.Account == "" {
		return "", "", errors.New("the account isn't known, so no key-pair token can be made. Set agent.account to orgname-account_name")
	}
	fp, err := Fingerprint(&k.Key.PublicKey)
	if err != nil {
		return "", "", err
	}
	sub := strings.ToUpper(k.Account) + "." + strings.ToUpper(k.User)
	claims := map[string]any{"iss": sub + "." + fp, "sub": sub, "iat": t.Unix(), "exp": t.Add(Lifetime).Unix()}
	head, _ := json.Marshal(map[string]string{"alg": "RS256", "typ": "JWT"})
	body, _ := json.Marshal(claims)
	enc := base64.RawURLEncoding
	signing := enc.EncodeToString(head) + "." + enc.EncodeToString(body)
	sum := sha256.Sum256([]byte(signing))
	sig, err := rsa.SignPKCS1v15(rand.Reader, k.Key, crypto.SHA256, sum[:])
	if err != nil {
		return "", "", err
	}
	k.token, k.expires = signing+"."+enc.EncodeToString(sig), t.Add(Lifetime)
	return k.token, TypeKeyPair, nil
}

// KeyError is a private key that can't be used.
type KeyError struct{ Msg string }

func (e *KeyError) Error() string { return e.Msg }

// LoadKey reads an RSA private key: a path to a PEM file, or the PEM text
// itself (from an environment variable). PKCS#8 keys may be encrypted with
// a passphrase (PBES2, as openssl pkcs8 -topk8 -v2 aes-256-cbc makes them).
func LoadKey(pathOrPEM, passphrase string) (*rsa.PrivateKey, error) {
	data := []byte(pathOrPEM)
	if !strings.Contains(pathOrPEM, "-----BEGIN") {
		b, err := os.ReadFile(pathOrPEM)
		if err != nil {
			return nil, &KeyError{fmt.Sprintf("can't read the private key file: %v", err)}
		}
		data = b
	}
	block, _ := pem.Decode(data)
	if block == nil {
		return nil, &KeyError{"the private key isn't in PEM form. It should start with -----BEGIN PRIVATE KEY-----"}
	}
	der := block.Bytes
	switch block.Type {
	case "ENCRYPTED PRIVATE KEY":
		if passphrase == "" {
			return nil, &KeyError{"the private key is encrypted. Set auth.private_key_passphrase"}
		}
		var err error
		if der, err = decryptPKCS8(der, passphrase); err != nil {
			return nil, err
		}
	case "RSA PRIVATE KEY":
		k, err := x509.ParsePKCS1PrivateKey(der)
		if err != nil {
			return nil, &KeyError{fmt.Sprintf("can't read the private key: %v", err)}
		}
		return k, nil
	case "PRIVATE KEY":
	default:
		return nil, &KeyError{fmt.Sprintf("a %s isn't a private key", strings.ToLower(block.Type))}
	}
	k, err := x509.ParsePKCS8PrivateKey(der)
	if err != nil {
		return nil, &KeyError{fmt.Sprintf("can't read the private key: %v", err)}
	}
	rk, ok := k.(*rsa.PrivateKey)
	if !ok {
		return nil, &KeyError{"the private key isn't an RSA key. Snowflake key-pair sign-in here needs RSA, 2048 bits or more"}
	}
	return rk, nil
}

var (
	oidPBES2      = asn1.ObjectIdentifier{1, 2, 840, 113549, 1, 5, 13}
	oidPBKDF2     = asn1.ObjectIdentifier{1, 2, 840, 113549, 1, 5, 12}
	oidHMACSHA1   = asn1.ObjectIdentifier{1, 2, 840, 113549, 2, 7}
	oidHMACSHA256 = asn1.ObjectIdentifier{1, 2, 840, 113549, 2, 9}
	oidHMACSHA512 = asn1.ObjectIdentifier{1, 2, 840, 113549, 2, 11}
	oidAES128CBC  = asn1.ObjectIdentifier{2, 16, 840, 1, 101, 3, 4, 1, 2}
	oidAES192CBC  = asn1.ObjectIdentifier{2, 16, 840, 1, 101, 3, 4, 1, 22}
	oidAES256CBC  = asn1.ObjectIdentifier{2, 16, 840, 1, 101, 3, 4, 1, 42}
)

type algorithm struct {
	Algorithm  asn1.ObjectIdentifier
	Parameters asn1.RawValue `asn1:"optional"`
}

type encryptedKeyInfo struct {
	Algorithm algorithm
	Data      []byte
}

type pbes2Params struct {
	KDF    algorithm
	Scheme algorithm
}

type pbkdf2Params struct {
	Salt       []byte
	Iterations int
	KeyLength  int       `asn1:"optional"`
	PRF        algorithm `asn1:"optional"`
}

// decryptPKCS8 decrypts a PBES2 EncryptedPrivateKeyInfo (RFC 8018) with
// PBKDF2 and AES-CBC.
func decryptPKCS8(der []byte, passphrase string) ([]byte, error) {
	bad := func(what string) error {
		return &KeyError{"can't decrypt the private key: " + what + ". Make it with: openssl pkcs8 -topk8 -v2 aes-256-cbc"}
	}
	var info encryptedKeyInfo
	if _, err := asn1.Unmarshal(der, &info); err != nil {
		return nil, bad("it isn't a PKCS#8 encrypted key")
	}
	if !info.Algorithm.Algorithm.Equal(oidPBES2) {
		return nil, bad("it uses an old encryption scheme (only PBES2 is read)")
	}
	var p pbes2Params
	if _, err := asn1.Unmarshal(info.Algorithm.Parameters.FullBytes, &p); err != nil || !p.KDF.Algorithm.Equal(oidPBKDF2) {
		return nil, bad("its key derivation isn't PBKDF2")
	}
	var kdf pbkdf2Params
	if _, err := asn1.Unmarshal(p.KDF.Parameters.FullBytes, &kdf); err != nil {
		return nil, bad("its PBKDF2 settings can't be read")
	}
	var prf func() hash.Hash
	switch {
	case len(kdf.PRF.Algorithm) == 0 || kdf.PRF.Algorithm.Equal(oidHMACSHA1):
		prf = sha1.New
	case kdf.PRF.Algorithm.Equal(oidHMACSHA256):
		prf = sha256.New
	case kdf.PRF.Algorithm.Equal(oidHMACSHA512):
		prf = sha512.New
	default:
		return nil, bad("its PBKDF2 hash isn't SHA-1, SHA-256 or SHA-512")
	}
	var size int
	switch {
	case p.Scheme.Algorithm.Equal(oidAES128CBC):
		size = 16
	case p.Scheme.Algorithm.Equal(oidAES192CBC):
		size = 24
	case p.Scheme.Algorithm.Equal(oidAES256CBC):
		size = 32
	default:
		return nil, bad("its cipher isn't AES-CBC")
	}
	var iv []byte
	if _, err := asn1.Unmarshal(p.Scheme.Parameters.FullBytes, &iv); err != nil || len(iv) != aes.BlockSize {
		return nil, bad("its IV can't be read")
	}
	key, err := pbkdf2.Key(prf, passphrase, kdf.Salt, kdf.Iterations, size)
	if err != nil {
		return nil, bad(err.Error())
	}
	block, err := aes.NewCipher(key)
	if err != nil || len(info.Data) == 0 || len(info.Data)%aes.BlockSize != 0 {
		return nil, bad("its data is the wrong length")
	}
	out := make([]byte, len(info.Data))
	cipher.NewCBCDecrypter(block, iv).CryptBlocks(out, info.Data)
	n := int(out[len(out)-1])
	if n == 0 || n > aes.BlockSize || n > len(out) {
		return nil, &KeyError{"can't decrypt the private key: is auth.private_key_passphrase right?"}
	}
	for _, b := range out[len(out)-n:] {
		if int(b) != n {
			return nil, &KeyError{"can't decrypt the private key: is auth.private_key_passphrase right?"}
		}
	}
	return out[:len(out)-n], nil
}

// EncryptPKCS8 encrypts a PKCS#8 key with PBES2 (PBKDF2 with HMAC-SHA256
// and AES-256-CBC), the way openssl pkcs8 -topk8 -v2 aes-256-cbc does. It's
// here for tests.
func EncryptPKCS8(der []byte, passphrase string, iterations int) ([]byte, error) {
	salt, iv := make([]byte, 16), make([]byte, aes.BlockSize)
	_, _ = rand.Read(salt)
	_, _ = rand.Read(iv)
	key, err := pbkdf2.Key(sha256.New, passphrase, salt, iterations, 32)
	if err != nil {
		return nil, err
	}
	n := aes.BlockSize - len(der)%aes.BlockSize
	data := append(append([]byte{}, der...), make([]byte, n)...)
	for i := len(der); i < len(data); i++ {
		data[i] = byte(n)
	}
	block, _ := aes.NewCipher(key)
	cipher.NewCBCEncrypter(block, iv).CryptBlocks(data, data)
	raw := func(v any) asn1.RawValue {
		b, _ := asn1.Marshal(v)
		return asn1.RawValue{FullBytes: b}
	}
	nullParams := asn1.RawValue{Tag: asn1.TagNull}
	kdf := struct {
		Salt       []byte
		Iterations int
		PRF        struct {
			Algorithm  asn1.ObjectIdentifier
			Parameters asn1.RawValue
		}
	}{Salt: salt, Iterations: iterations}
	kdf.PRF.Algorithm, kdf.PRF.Parameters = oidHMACSHA256, nullParams
	params := pbes2Params{KDF: algorithm{oidPBKDF2, raw(kdf)}, Scheme: algorithm{oidAES256CBC, raw(iv)}}
	return asn1.Marshal(encryptedKeyInfo{Algorithm: algorithm{oidPBES2, raw(params)}, Data: data})
}
