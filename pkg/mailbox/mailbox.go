// Package mailbox ist die Protokollschicht des Posteingangs (Modul mail,
// Posteingang_Konzept.txt 1): Das Modul kennt nur die Schnittstelle Session, die
// Protokolle sind Adapter dahinter, die Anmeldung ist davon getrennt.
//
//   - Protokolladapter: IMAP (imap.go); später Gmail-API, eigenes coremesh-Postfach.
//   - Anmeldung: Passwort bzw. App-Passwort (AuthPassword); später OAuth 2.0.
//
// Gelesen wird ohne Änderung im Postfach (IMAP: EXAMINE und BODY.PEEK, das
// Kennzeichen „gelesen“ bleibt). Geändert wird nur mit Trash: Nachrichten in den
// Papierkorb verschieben.
//
// Daneben: Parse zerlegt eine Nachricht (RFC 822) in Kopf, Text mit Absätzen,
// Teile und weitergeleitete Mails (parse.go, html.go, forward.go).
package mailbox

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"time"
)

// Rollen der Ordner (unabhängig von der Sprache des Postfachs, IMAP SPECIAL-USE).
const (
	RoleInbox = "INBOX"
	RoleSent  = "SENT"
	RoleTrash = "TRASH"
	RoleAll   = "ALL"
)

// Anmeldearten.
const (
	AuthPassword = "PASSWORD" // Passwort bzw. App-Passwort
	AuthOAuth2   = "OAUTH2"   // Secret = Zugriffstoken (IMAP: SASL XOAUTH2)
)

// Account: Zugang zu einem Postfach.
type Account struct {
	Protocol string // z. B. IMAP
	Host     string
	Port     int
	TLS      bool // ohne TLS nur für localhost (Test)
	User     string
	Auth     string // AuthPassword
	Secret   string // Passwort bzw. App-Passwort (nie ins Log)
	Timeout  time.Duration
}

// Folder: ein Ordner bzw. Label.
type Folder struct {
	Name    string // wie im Protokoll (für Befehle)
	Display string // lesbar (IMAP: modified UTF-7 dekodiert)
	Role    string // RoleInbox, RoleSent, RoleTrash, RoleAll oder leer
}

// State: Zustand eines geöffneten Ordners.
type State struct {
	Validity uint32 // IMAP UIDVALIDITY: ändert er sich, gelten die UIDs nicht mehr
	Count    int
}

// Item: eine Nachricht im Ordner (ohne Inhalt).
type Item struct {
	UID        uint32
	Date       time.Time // Eingang im Postfach (IMAP INTERNALDATE)
	Size       int
	ProviderID string // eindeutig über Ordner hinweg, falls bekannt (Gmail X-GM-MSGID)
}

// Session: geöffnete Verbindung zu einem Postfach.
type Session interface {
	Folders(ctx context.Context) ([]Folder, error)
	// Open öffnet einen Ordner nur zum Lesen.
	Open(ctx context.Context, folder string) (State, error)
	// UIDs: alle Kennungen des geöffneten Ordners (seit since, falls gesetzt), aufsteigend.
	UIDs(ctx context.Context, since time.Time) ([]uint32, error)
	// Items: Datum, Größe und Kennung des Anbieters für die angegebenen UIDs.
	Items(ctx context.Context, uids []uint32) ([]Item, error)
	// Fetch: die Nachricht im Original (RFC 822).
	Fetch(ctx context.Context, uid uint32) ([]byte, error)
	// Trash: Nachrichten des Ordners in den Papierkorb verschieben.
	Trash(ctx context.Context, folder string, uids []uint32) error
	// Move (seit 0.9.3 des Plugins mail): Nachrichten des Ordners in den Ordner target
	// verschieben (bei Gmail: Label); fehlt er, wird er angelegt.
	Move(ctx context.Context, folder string, uids []uint32, target string) error
	Close() error
}

// Dialer öffnet eine Session für ein Protokoll.
type Dialer func(ctx context.Context, a Account) (Session, error)

var dialers = map[string]Dialer{}

// Register meldet einen Protokolladapter an (init der Adapter).
func Register(protocol string, d Dialer) { dialers[protocol] = d }

// Protocols: angemeldete Protokolle (sortiert).
func Protocols() []string {
	out := make([]string, 0, len(dialers))
	for p := range dialers {
		out = append(out, p)
	}
	sort.Strings(out)
	return out
}

// ErrProtocol: Protokoll ohne Adapter.
var ErrProtocol = errors.New("Protokoll nicht unterstützt")

// ErrAuth: Anmeldung abgelehnt.
var ErrAuth = errors.New("Anmeldung abgelehnt")

// Dial öffnet eine Session über den Adapter des Protokolls.
func Dial(ctx context.Context, a Account) (Session, error) {
	d, ok := dialers[a.Protocol]
	if !ok {
		return nil, fmt.Errorf("%w: %q", ErrProtocol, a.Protocol)
	}
	if a.Auth == "" {
		a.Auth = AuthPassword
	}
	if a.Auth != AuthPassword && a.Auth != AuthOAuth2 {
		return nil, fmt.Errorf("Anmeldeart %s nicht unterstützt", a.Auth)
	}
	if a.Timeout == 0 {
		a.Timeout = 60 * time.Second
	}
	return d(ctx, a)
}

// FolderByRole: erster Ordner mit der Rolle.
func FolderByRole(fs []Folder, role string) (Folder, bool) {
	for _, f := range fs {
		if f.Role == role {
			return f, true
		}
	}
	return Folder{}, false
}
