// Package llamacpp bettet llama.cpp (llama-server mit seinen Bibliotheken) für die
// Plattform ein, für die das Plugin gebaut wird – jede Plattform nur ihr eigenes Archiv.
// tools/fetch-llama.sh lädt es vor dem Bauen nach bin/<os>-<arch>/llama.tar.gz; fehlt
// die Datei, liefert Archive nil und das Plugin nimmt server_path aus der Konfiguration.
package llamacpp

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

// Platform: <os>-<arch> des eingebetteten Archivs ("" = keins).
func Platform() string { return platform }

// Archive: eingebettetes Archiv (tar.gz); nil, wenn nicht eingebettet.
func Archive() []byte {
	if platform == "" {
		return nil
	}
	b, err := files.ReadFile("bin/" + platform + "/llama.tar.gz")
	if err != nil || len(b) == 0 {
		return nil
	}
	return b
}

// Version: llama.cpp-Fassung des eingebetteten Archivs ("" = keins).
func Version() string {
	if platform == "" {
		return ""
	}
	b, err := files.ReadFile("bin/" + platform + "/llama.tar.gz.version")
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

// ServerName: Dateiname des Servers auf dieser Plattform.
func ServerName() string {
	if runtime.GOOS == "windows" {
		return "llama-server.exe"
	}
	return "llama-server"
}

// Extract packt das Archiv nach dir/<prüfsumme> aus, sofern dort noch nicht vollständig
// vorhanden, und liefert den Pfad des Servers. Ein unverändertes Archiv wird nicht neu
// geschrieben (Marke .ok); alte Verzeichnisse daneben werden entfernt.
func Extract(archive []byte, dir string) (string, error) {
	if len(archive) == 0 {
		return "", errors.New("llama.cpp ist für diese Plattform nicht eingebettet")
	}
	sum := sha256.Sum256(archive)
	id := hex.EncodeToString(sum[:8])
	target := filepath.Join(dir, id)
	server := filepath.Join(target, ServerName())
	if _, err := os.Stat(filepath.Join(target, ".ok")); err == nil {
		return server, nil
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	tmp, err := os.MkdirTemp(dir, ".auspacken-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(tmp)
	if err := untar(archive, tmp); err != nil {
		return "", err
	}
	if _, err := os.Stat(filepath.Join(tmp, ServerName())); err != nil {
		return "", fmt.Errorf("llama.cpp: %s fehlt im Archiv", ServerName())
	}
	if err := os.WriteFile(filepath.Join(tmp, ".ok"), []byte(Version()+"\n"), 0o644); err != nil {
		return "", err
	}
	_ = os.RemoveAll(target)
	if err := os.Rename(tmp, target); err != nil {
		return "", err
	}
	// Ältere Fassungen entfernen (nur Verzeichnisse mit Marke; laufende Server haben
	// unter Linux/macOS ihre Dateien weiter offen, unter Windows scheitert das Löschen).
	if ents, err := os.ReadDir(dir); err == nil {
		for _, e := range ents {
			if e.IsDir() && e.Name() != id && !strings.HasPrefix(e.Name(), ".") {
				if _, err := os.Stat(filepath.Join(dir, e.Name(), ".ok")); err == nil {
					_ = os.RemoveAll(filepath.Join(dir, e.Name()))
				}
			}
		}
	}
	return server, nil
}

func untar(archive []byte, dst string) error {
	zr, err := gzip.NewReader(bytes.NewReader(archive))
	if err != nil {
		return err
	}
	tr := tar.NewReader(zr)
	for {
		h, err := tr.Next()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		name := filepath.Clean(h.Name)
		if name == "." {
			continue
		}
		if filepath.IsAbs(name) || strings.HasPrefix(name, ".."+string(filepath.Separator)) || name == ".." {
			return fmt.Errorf("llama.cpp: ungültiger Pfad im Archiv: %s", h.Name)
		}
		p := filepath.Join(dst, name)
		switch h.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(p, 0o755); err != nil {
				return err
			}
		case tar.TypeSymlink:
			if filepath.IsAbs(h.Linkname) || strings.Contains(h.Linkname, "..") {
				return fmt.Errorf("llama.cpp: ungültiger Verweis im Archiv: %s", h.Linkname)
			}
			if err := os.Symlink(h.Linkname, p); err != nil {
				return err
			}
		case tar.TypeReg:
			if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
				return err
			}
			f, err := os.OpenFile(p, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, os.FileMode(h.Mode)&0o755|0o600)
			if err != nil {
				return err
			}
			if _, err := io.Copy(f, tr); err != nil {
				f.Close()
				return err
			}
			if err := f.Close(); err != nil {
				return err
			}
		}
	}
}
