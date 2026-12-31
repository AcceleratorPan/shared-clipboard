package server

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"sclip/internal/proto"
)

type Device struct {
	ID          string    `json:"id"`
	Name        string    `json:"name"`
	TokenSHA256 string    `json:"token_sha256"`
	PairedAt    time.Time `json:"paired_at"`
}

type pairing struct {
	Expires time.Time `json:"expires"`
}

func removeRecord(path string) error {
	if err := os.Remove(path); err != nil {
		return err
	}
	return syncDir(filepath.Dir(path))
}

func save(path string, data []byte) error {
	dir := filepath.Dir(path)
	f, err := os.CreateTemp(dir, "*.tmp")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err = f.Write(data); err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	if err = os.Rename(f.Name(), path); err != nil {
		return err
	}
	return syncDir(dir)
}

func readJSON(path string, v any) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	return json.Unmarshal(data, v)
}

func prepare(dir string) (tls.Certificate, error) {
	var cert tls.Certificate
	for _, sub := range []string{"", "devices", "pairings"} {
		if err := os.MkdirAll(filepath.Join(dir, sub), 0700); err != nil {
			return cert, err
		}
	}
	entries, err := os.ReadDir(filepath.Join(dir, "pairings"))
	if err != nil {
		return cert, err
	}
	for _, e := range entries {
		if !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		path := filepath.Join(dir, "pairings", e.Name())
		var p pairing
		if err := readJSON(path, &p); os.IsNotExist(err) {
			continue
		} else if err != nil {
			return cert, err
		}
		if !time.Now().Before(p.Expires) {
			if err := removeRecord(path); err != nil && !os.IsNotExist(err) {
				return cert, err
			}
		}
	}

	cp, kp := filepath.Join(dir, "cert.pem"), filepath.Join(dir, "key.pem")
	// The certificate is saved last, so a key without one is an unfinished first start.
	if _, err := os.Stat(cp); os.IsNotExist(err) {
		key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			return cert, err
		}
		now := time.Now()
		t := &x509.Certificate{
			Subject:   pkix.Name{CommonName: "sclipd"},
			NotBefore: now,
			NotAfter:  now.AddDate(100, 0, 0),
			KeyUsage:  x509.KeyUsageDigitalSignature,
		}
		der, err := x509.CreateCertificate(rand.Reader, t, t, &key.PublicKey, key)
		if err != nil {
			return cert, err
		}
		priv, err := x509.MarshalECPrivateKey(key)
		if err != nil {
			return cert, err
		}
		if err := save(kp, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: priv})); err != nil {
			return cert, err
		}
		if err := save(cp, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})); err != nil {
			return cert, err
		}
	}
	return tls.LoadX509KeyPair(cp, kp)
}

var encoding = base64.RawURLEncoding.Strict()
var validID = regexp.MustCompile("^[0-9a-f]{32}$")

func digest(b []byte) string {
	return fmt.Sprintf("%x", sha256.Sum256(b))
}

func NewPairingCode(dir string) (string, error) {
	cert, err := prepare(dir)
	if err != nil {
		return "", err
	}
	secret := make([]byte, 16)
	rand.Read(secret)
	data, err := json.Marshal(pairing{time.Now().Add(10 * time.Minute)})
	if err != nil {
		return "", err
	}
	if err := save(filepath.Join(dir, "pairings", digest(secret)+".json"), data); err != nil {
		return "", err
	}
	pin := sha256.Sum256(cert.Certificate[0])
	return encoding.EncodeToString(append(secret, pin[:]...)), nil
}

var errPairing = errors.New("The pairing code is invalid or expired.")

func claim(dir string, req proto.PairRequest) (proto.PairResponse, error) {
	var result proto.PairResponse
	secret, err := encoding.DecodeString(req.Secret)
	if err != nil || len(secret) != 16 {
		return result, errPairing
	}
	path := filepath.Join(dir, "pairings", digest(secret)+".json")
	var p pairing
	if err := readJSON(path, &p); err != nil {
		if os.IsNotExist(err) {
			return result, errPairing
		}
		return result, err
	}
	if err := removeRecord(path); err != nil {
		if os.IsNotExist(err) {
			return result, errPairing
		}
		return result, err
	}
	if !time.Now().Before(p.Expires) {
		return result, errPairing
	}
	id, token := make([]byte, 16), make([]byte, 32)
	rand.Read(id)
	rand.Read(token)
	d := Device{hex.EncodeToString(id), req.Name, digest(token), time.Now().UTC()}
	data, err := json.Marshal(d)
	if err != nil {
		return result, err
	}
	if err := save(devicePath(dir, d.ID), data); err != nil {
		return result, err
	}
	return proto.PairResponse{DeviceID: d.ID, Token: d.ID + "." + encoding.EncodeToString(token)}, nil
}

func devicePath(dir, id string) string {
	return filepath.Join(dir, "devices", id+".json")
}

func authenticate(dir, auth string) (Device, bool) {
	var d Device
	token, bearer := strings.CutPrefix(auth, "Bearer ")
	id, secret, _ := strings.Cut(token, ".")
	if !bearer || !validID.MatchString(id) || len(secret) != encoding.EncodedLen(32) {
		return d, false
	}
	raw, err := encoding.DecodeString(secret)
	if err != nil || readJSON(devicePath(dir, id), &d) != nil {
		return d, false
	}
	return d, subtle.ConstantTimeCompare([]byte(digest(raw)), []byte(d.TokenSHA256)) == 1
}

func Devices(dir string) ([]Device, error) {
	entries, err := os.ReadDir(filepath.Join(dir, "devices"))
	if err != nil {
		return nil, err
	}
	var devices []Device
	for _, e := range entries {
		if !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		var d Device
		if err := readJSON(filepath.Join(dir, "devices", e.Name()), &d); err != nil {
			return nil, err
		}
		devices = append(devices, d)
	}
	return devices, nil
}

func Revoke(dir, id string) error {
	if !validID.MatchString(id) {
		return errors.New("invalid device id")
	}
	return removeRecord(devicePath(dir, id))
}
