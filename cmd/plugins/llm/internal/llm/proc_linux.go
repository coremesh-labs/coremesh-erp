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

// prepareCmd: Der Server endet mit dem Modul, auch wenn dieses abstürzt (Pdeathsig).
func prepareCmd(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGKILL, Setpgid: true}
}

func afterStart(*exec.Cmd) {}

// killStale beendet Server, die ein früherer Lauf hinterlassen hat (PID-Datei), sofern
// der Prozess wirklich ein llama-server ist.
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
		exe, err := os.Readlink("/proc/" + strconv.Itoa(pid) + "/exe")
		if err != nil || !strings.Contains(filepath.Base(exe), "llama-server") {
			continue
		}
		if p, err := os.FindProcess(pid); err == nil {
			_ = p.Kill()
			log.Warn("Sprachmodell: übrig gebliebenen Server beendet", "pid", pid)
		}
	}
}
