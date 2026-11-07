package mail

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/coremesh-labs/coremesh/pkg/sdk/crud"
	"golang.org/x/crypto/chacha20poly1305"
)

// Passwörter der Postfächer: mit einem Hauptschlüssel verschlüsselt (XChaCha20-Poly1305,
// wie die Geheimnisse der Sichten). Der Hauptschlüssel liegt in einer Datei außerhalb der
// Datenbank (Einstellung key_file, Standard data/keys/mail-master.key) und wird beim
// ersten Gebrauch erzeugt – nie still neu, wenn schon Passwörter gespeichert sind.

const defaultKeyFile = "data/keys/mail-master.key"

func (m *Module) master(ctx context.Context) ([]byte, error) {
	m.keyMu.Lock()
	defer m.keyMu.Unlock()
	if m.masterKey != nil {
		return m.masterKey, nil
	}
	path := firstNonEmpty(m.cfg.KeyFile, defaultKeyFile)
	b, err := os.ReadFile(path)
	switch {
	case err == nil:
		k, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(b)))
		if err != nil || len(k) != chacha20poly1305.KeySize {
			return nil, fmt.Errorf("Hauptschlüssel %s unlesbar", path)
		}
		m.masterKey = k
		return k, nil
	case !errors.Is(err, os.ErrNotExist):
		return nil, err
	}
	if r, err := m.one(ctx, "SELECT 1 FROM mail__secret"); err == nil && r != nil {
		return nil, fmt.Errorf("Hauptschlüssel %s fehlt, es sind aber verschlüsselte Passwörter gespeichert – Sicherung einspielen bzw. Passwort neu eintragen", path)
	}
	k := make([]byte, chacha20poly1305.KeySize)
	if _, err := rand.Read(k); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	if err := os.WriteFile(path, []byte(base64.StdEncoding.EncodeToString(k)+"\n"), 0o600); err != nil {
		return nil, err
	}
	m.masterKey = k
	return k, nil
}

func (m *Module) seal(ctx context.Context, plain string) (string, error) {
	k, err := m.master(ctx)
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
	return "x1:" + base64.StdEncoding.EncodeToString(a.Seal(nonce, nonce, []byte(plain), nil)), nil
}

func (m *Module) unseal(ctx context.Context, s string) (string, error) {
	b64, ok := strings.CutPrefix(s, "x1:")
	if !ok {
		return "", fmt.Errorf("Passwort unbekannt verschlüsselt")
	}
	b, err := base64.StdEncoding.DecodeString(b64)
	if err != nil {
		return "", err
	}
	k, err := m.master(ctx)
	if err != nil {
		return "", err
	}
	a, err := chacha20poly1305.NewX(k)
	if err != nil {
		return "", err
	}
	if len(b) < a.NonceSize() {
		return "", fmt.Errorf("Passwort beschädigt")
	}
	p, err := a.Open(nil, b[:a.NonceSize()], b[a.NonceSize():], nil)
	if err != nil {
		return "", fmt.Errorf("Passwort passt nicht zum Hauptschlüssel – bitte neu eintragen")
	}
	return string(p), nil
}

func (m *Module) storeSecret(ctx context.Context, cc, box, plain string) error {
	sealed, err := m.seal(ctx, plain)
	if err != nil {
		return err
	}
	if _, err := m.db.Exec(ctx, "DELETE FROM mail__secret WHERE company_code = ? AND mailbox = ?", cc, box); err != nil {
		return err
	}
	_, err = m.db.Exec(ctx, "INSERT INTO mail__secret (company_code, mailbox, value, changed_at) VALUES (?, ?, ?, ?)", cc, box, sealed, m.stamp())
	return err
}

func (m *Module) secret(ctx context.Context, cc, box string) (string, error) {
	r, err := m.one(ctx, "SELECT value FROM mail__secret WHERE company_code = ? AND mailbox = ?", cc, box)
	if err != nil {
		return "", err
	}
	if r == nil {
		return "", crud.Invalid("Postfach %s: Passwort fehlt (am Postfach eintragen)", box)
	}
	return m.unseal(ctx, crud.Str(r[0]))
}

func (m *Module) hasSecret(ctx context.Context, cc, box string) bool {
	r, err := m.one(ctx, "SELECT 1 FROM mail__secret WHERE company_code = ? AND mailbox = ?", cc, box)
	return err == nil && r != nil
}
