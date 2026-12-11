package llm

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// ensureModel stellt die Modelldatei bereit: vorhanden und geprüft → sofort; fehlt sie
// oder stimmt die Prüfsumme nicht, wird sie (sofern erlaubt) von der Herkunft geladen,
// mit Fortsetzung eines abgebrochenen Downloads. progress meldet den Stand.
//
// Im gemeinsamen Dienst liegen die Dateien im gemeinsamen Verzeichnis (models); fehlt eine
// dort, liegt aber noch in der Ablage der Installation (models_dir), wird sie per Hardlink
// (sonst Kopie) übernommen. Eine Sperre je Datei verhindert, dass zwei Installationen
// dieselbe Datei zugleich laden.
func (m *Module) ensureModel(ctx context.Context, x model, progress func(string)) (string, error) {
	dir := m.cfg.ModelsDir
	if m.shared != nil {
		dir = m.shared.modelsDir()
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	path := filepath.Join(dir, x.File)
	if ok, err := verified(path, x.SHA); err != nil {
		return "", err
	} else if ok {
		return path, nil
	}
	if m.shared != nil {
		unlock, err := waitLock(ctx, path+".lock")
		if err != nil {
			return "", err
		}
		defer unlock()
		if ok, err := verified(path, x.SHA); err != nil || ok { // inzwischen von einer anderen Installation geladen
			return path, err
		}
		if ok, err := adopt(filepath.Join(m.cfg.ModelsDir, x.File), path, x.SHA); err != nil {
			m.log.Warn("Sprachmodell: Datei der Installation nicht übernommen", "file", x.File, "err", err.Error())
		} else if ok {
			m.log.Info("Sprachmodell: Modelldatei in den gemeinsamen Dienst übernommen", "model", x.Code, "file", path)
			return path, nil
		}
	}
	if _, err := os.Stat(path); err == nil {
		m.log.Warn("Sprachmodell: Prüfsumme der Datei stimmt nicht, wird neu geladen", "file", path)
		_ = os.Rename(path, path+".falsch")
	}
	if x.URL == "" {
		return "", fmt.Errorf("Datei %s fehlt in %s (keine Herkunft angegeben)", x.File, dir)
	}
	if !on(m.cfg.Download, true) {
		return "", fmt.Errorf("Datei %s fehlt in %s (Herunterladen ist abgeschaltet)", x.File, dir)
	}
	m.log.Info("Sprachmodell: lade Modelldatei", "model", x.Code, "url", x.URL)
	if err := download(ctx, x.URL, path+".part", progress); err != nil {
		return "", err
	}
	sum, err := fileSHA(path + ".part")
	if err != nil {
		return "", err
	}
	if x.SHA != "" && sum != x.SHA {
		_ = os.Remove(path + ".part")
		return "", fmt.Errorf("Prüfsumme der geladenen Datei %s stimmt nicht (%s statt %s)", x.File, sum[:12], x.SHA[:12])
	}
	if err := os.Rename(path+".part", path); err != nil {
		return "", err
	}
	_ = os.Remove(path + ".falsch")
	if err := writeMark(path, sum); err != nil {
		return "", err
	}
	m.log.Info("Sprachmodell: Modelldatei geladen", "model", x.Code, "file", path)
	return path, nil
}

// verified: Datei vorhanden und Prüfsumme passt. Die Prüfung (bei großen Dateien einige
// Sekunden) wird in <datei>.sha256 mit Größe und Zeit gemerkt.
func verified(path, want string) (bool, error) {
	fi, err := os.Stat(path)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	} else if err != nil {
		return false, err
	}
	if want == "" {
		return true, nil
	}
	if b, err := os.ReadFile(path + ".sha256"); err == nil {
		f := strings.Fields(string(b))
		if len(f) == 3 && f[0] == want && f[1] == fmt.Sprint(fi.Size()) && f[2] == fmt.Sprint(fi.ModTime().UnixNano()) {
			return true, nil
		}
	}
	sum, err := fileSHA(path)
	if err != nil {
		return false, err
	}
	if sum != want {
		return false, nil
	}
	return true, writeMark(path, sum)
}

func writeMark(path, sum string) error {
	fi, err := os.Stat(path)
	if err != nil {
		return err
	}
	return os.WriteFile(path+".sha256", []byte(fmt.Sprintf("%s %d %d\n", sum, fi.Size(), fi.ModTime().UnixNano())), 0o644)
}

func fileSHA(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// download lädt url nach dst und setzt einen abgebrochenen Download fort (Range).
func download(ctx context.Context, url, dst string, progress func(string)) error {
	var have int64
	if fi, err := os.Stat(dst); err == nil {
		have = fi.Size()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	if have > 0 {
		req.Header.Set("Range", fmt.Sprintf("bytes=%d-", have))
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return fmt.Errorf("Herunterladen: %w", err)
	}
	defer resp.Body.Close()
	flags := os.O_CREATE | os.O_WRONLY
	switch resp.StatusCode {
	case http.StatusPartialContent:
		flags |= os.O_APPEND
	case http.StatusOK:
		have = 0
		flags |= os.O_TRUNC
	case http.StatusRequestedRangeNotSatisfiable: // schon vollständig
		return nil
	default:
		return fmt.Errorf("Herunterladen: %s", resp.Status)
	}
	total := have + resp.ContentLength
	f, err := os.OpenFile(dst, flags, 0o644)
	if err != nil {
		return err
	}
	defer f.Close()
	buf := make([]byte, 1<<20)
	last := time.Time{}
	done := have
	for {
		n, rerr := resp.Body.Read(buf)
		if n > 0 {
			if _, err := f.Write(buf[:n]); err != nil {
				return err
			}
			done += int64(n)
			if time.Since(last) > 2*time.Second {
				last = time.Now()
				if total > 0 {
					progress(fmt.Sprintf("%d von %d MB (%d %%)", done>>20, total>>20, done*100/total))
				} else {
					progress(fmt.Sprintf("%d MB", done>>20))
				}
			}
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			return fmt.Errorf("Herunterladen abgebrochen bei %d MB (wird fortgesetzt): %w", done>>20, rerr)
		}
	}
	return f.Sync()
}

// adopt übernimmt eine geprüfte Datei src nach dst: Hardlink, wenn möglich, sonst Kopie.
// false ohne Fehler: src fehlt oder passt nicht zur Prüfsumme.
func adopt(src, dst, sha string) (bool, error) {
	if src == dst {
		return false, nil
	}
	if ok, err := verified(src, sha); err != nil || !ok {
		return false, err
	}
	_ = os.Remove(dst)
	if err := os.Link(src, dst); err != nil {
		if err := copyFile(src, dst+".part"); err != nil {
			_ = os.Remove(dst + ".part")
			return false, err
		}
		if err := os.Rename(dst+".part", dst); err != nil {
			return false, err
		}
	}
	return verified(dst, sha)
}

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.Create(dst)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	if err := out.Sync(); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}
