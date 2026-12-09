//go:build !linux && !windows

package llm

import (
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
)

// prepareCmd: eigene Prozessgruppe. Ohne Pdeathsig (macOS) räumt killStale beim nächsten
// Start auf, falls das Modul abgestürzt ist.
func prepareCmd(cmd *exec.Cmd) { cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true} }

func afterStart(*exec.Cmd) {}

// killStale beendet Server eines früheren Laufs (PID-Datei), sofern der Prozess laut ps
// wirklich ein llama-server ist.
func killStale(dir string, log *slog.Logger) {
	files, _ := filepath.Glob(filepath.Join(dir, "*.pid"))
	for _, f := range files {
		b, err := os.ReadFile(f)
		_ = os.Remove(f)
		if err != nil {
			continue
		}
		pid, err := strconv.Atoi(strings.TrimSpace(string(b)))
		if err != nil || pid <= 1 {
			continue
		}
		out, err := exec.Command("ps", "-p", strconv.Itoa(pid), "-o", "comm=").Output()
		if err != nil || !strings.Contains(string(out), "llama-server") {
			continue
		}
		if p, err := os.FindProcess(pid); err == nil {
			_ = p.Kill()
			log.Warn("Sprachmodell: übrig gebliebenen Server beendet", "pid", pid)
		}
	}
}
