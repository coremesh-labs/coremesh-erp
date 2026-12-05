// Package sealbox verschlüsselt kurze Geheimnisse (Passwörter, Zugangsdaten) mit
// einem Hauptschlüssel, der in einer Datei außerhalb der Datenbank liegt
// (XChaCha20-Poly1305, Format "x1:<base64(nonce|ciphertext)>").
//
// Der Hauptschlüssel wird beim ersten Gebrauch erzeugt – aber nie still neu, wenn
// schon verschlüsselte Werte gespeichert sind (InUse): Dann fehlt die Datei, und
// die Sicherung muss eingespielt werden.
package sealbox

import (
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"golang.org/x/crypto/chacha20poly1305"
)

const prefix = "x1:"

// Box hält den Hauptschlüssel einer Datei.
type Box struct {
	// Path: Datei des Hauptschlüssels (z. B. data/keys/contract-master.key).
	Path string
	// InUse meldet, ob schon verschlüsselte Werte gespeichert sind; dann wird
	// ein fehlender Schlüssel nicht neu erzeugt.
	InUse func() bool

	mu  sync.Mutex
	key []byte
}

func (b *Box) master() ([]byte, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.key != nil {
		return b.key, nil
	}
	raw, err := os.ReadFile(b.Path)
	switch {
	case err == nil:
		k, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(raw)))
		if err != nil || len(k) != chacha20poly1305.KeySize {
			return nil, fmt.Errorf("Hauptschlüssel %s unlesbar", b.Path)
		}
		b.key = k
		return k, nil
	case !errors.Is(err, os.ErrNotExist):
		return nil, err
	}
	if b.InUse != nil && b.InUse() {
		return nil, fmt.Errorf("Hauptschlüssel %s fehlt, es sind aber verschlüsselte Zugangsdaten gespeichert – Sicherung einspielen bzw. Passwörter neu eintragen", b.Path)
	}
	k := make([]byte, chacha20poly1305.KeySize)
	if _, err := rand.Read(k); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Dir(b.Path), 0o700); err != nil {
		return nil, err
	}
	if err := os.WriteFile(b.Path, []byte(base64.StdEncoding.EncodeToString(k)+"\n"), 0o600); err != nil {
		return nil, err
	}
	b.key = k
	return k, nil
}

// Seal verschlüsselt plain.
func (b *Box) Seal(plain string) (string, error) {
	k, err := b.master()
	if err != nil {
		return "", err
	}
	a, err := chacha20poly1305.NewX(k)
	if err != nil {
		return "", err
	}
	nonce := make([]byte, a.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return "", err
	}
	return prefix + base64.StdEncoding.EncodeToString(a.Seal(nonce, nonce, []byte(plain), nil)), nil
}

// Open entschlüsselt einen Wert von Seal.
func (b *Box) Open(sealed string) (string, error) {
	b64, ok := strings.CutPrefix(sealed, prefix)
	if !ok {
		return "", fmt.Errorf("Geheimnis unbekannt verschlüsselt")
	}
	raw, err := base64.StdEncoding.DecodeString(b64)
	if err != nil {
		return "", err
	}
	k, err := b.master()
	if err != nil {
		return "", err
	}
	a, err := chacha20poly1305.NewX(k)
	if err != nil {
		return "", err
	}
	if len(raw) < a.NonceSize() {
		return "", fmt.Errorf("Geheimnis beschädigt")
	}
	p, err := a.Open(nil, raw[:a.NonceSize()], raw[a.NonceSize():], nil)
	if err != nil {
		return "", fmt.Errorf("Geheimnis passt nicht zum Hauptschlüssel %s – bitte neu eintragen", b.Path)
	}
	return string(p), nil
}
