#!/usr/bin/env bash
# Lädt llama.cpp (llama-server) für das Plugin llm herunter und legt nur den Server mit
# seinen Bibliotheken als tar.gz zum Einbetten ab:
#   cmd/plugins/llm/internal/llamacpp/bin/<os>-<arch>/llama.tar.gz (+ .version)
# (nicht im Git). Jede Plattform bettet nur ihr eigenes Archiv ein (Build-Tags). Fehlt die
# Datei, baut das Plugin trotzdem – dann gilt server_path aus der Konfiguration.
#   tools/fetch-llama.sh              für die eigene Plattform (go env GOOS/GOARCH)
#   tools/fetch-llama.sh linux amd64  für eine bestimmte
#   tools/fetch-llama.sh all          für alle unterstützten
# Umgebung: LLAMA_VERSION (Standard b13132), FETCH_RETRIES (5), FETCH_WAIT (Sekunden, 5).
set -euo pipefail
cd "$(dirname "$0")/.."

version="${LLAMA_VERSION:-b13132}"
retries="${FETCH_RETRIES:-5}"
wait="${FETCH_WAIT:-5}"
dest=cmd/plugins/llm/internal/llamacpp/bin

# Prozessor-Fassungen (wählen die passende Variante AVX2/AVX-512 selbst). Linux x64 mit
# Vulkan: rechnet auf der Grafik, sofern vorhanden (Treiber mesa-vulkan-drivers), sonst auf
# dem Prozessor – die Vulkan-Fassung enthält auch alle Prozessor-Varianten.
# macOS arm64 rechnet über Metal auf der Grafik.
asset() {
    case "$1-$2" in
        linux-amd64) echo "ubuntu-vulkan-x64.tar.gz" ;;
        linux-arm64) echo "ubuntu-arm64.tar.gz" ;;
        darwin-amd64) echo "macos-x64.tar.gz" ;;
        darwin-arm64) echo "macos-arm64.tar.gz" ;;
        windows-amd64) echo "win-cpu-x64.zip" ;;
        windows-arm64) echo "win-cpu-arm64.zip" ;;
        *) return 1 ;;
    esac
}

fetch() {
    local os=$1 arch=$2 a out tmp dir
    a=$(asset "$os" "$arch") || { echo "llama.cpp: keine Ausgabe für $os-$arch" >&2; return 0; }
    out="$dest/$os-$arch/llama.tar.gz"
    if [ -s "$out" ] && [ -s "$out.version" ] && [ "$(cat "$out.version")" = "$version" ] &&
        [ "$(cat "$out.asset" 2>/dev/null)" = "$a" ]; then
        echo "llama.cpp $version für $os-$arch vorhanden"
        return 0
    fi
    url="https://github.com/ggml-org/llama.cpp/releases/download/$version/llama-$version-bin-$a"
    tmp=$(mktemp -d)
    trap 'rm -rf "$tmp"' RETURN
    local n=1
    until curl -fsSL --connect-timeout 20 --max-time 900 -o "$tmp/pkg" "$url"; do
        if [ "$n" -ge "$retries" ]; then
            echo "llama.cpp: Download fehlgeschlagen nach $n Versuchen: $url" >&2
            return 1
        fi
        echo "llama.cpp: Versuch $n fehlgeschlagen, neuer Versuch in ${wait}s …" >&2
        sleep "$wait"
        n=$((n + 1))
    done
    mkdir -p "$tmp/x" "$tmp/keep"
    case "$a" in
        *.zip) (cd "$tmp/x" && unzip -q ../pkg) ;;
        *) tar -xzf "$tmp/pkg" -C "$tmp/x" ;;
    esac
    # Verzeichnis mit dem Server finden (Archive haben je nach Plattform einen Ordner davor).
    dir=$(dirname "$(find "$tmp/x" \( -name llama-server -o -name llama-server.exe \) -type f | head -1)")
    [ -n "$dir" ] && [ "$dir" != . ] || { echo "llama.cpp: llama-server nicht im Archiv $a" >&2; return 1; }
    # Server und Bibliotheken (mit Verweisen), keine weiteren Werkzeuge.
    (cd "$dir" && for f in llama-server llama-server.exe *.so *.so.* *.dylib *.dll LICENSE*; do
        [ -e "$f" ] || [ -L "$f" ] || continue
        # Bibliotheken der übrigen Werkzeuge (bench, cli, quantize …) braucht der Server nicht.
        case "$f" in
            *server-impl*) ;;
            *-impl.so | *-impl.dll | *-impl.dylib) continue ;;
        esac
        cp -a "$f" "$tmp/keep/"
    done)
    mkdir -p "$dest/$os-$arch"
    tar -czf "$out" -C "$tmp/keep" .
    echo "$version" > "$out.version"
    echo "$a" > "$out.asset"
    echo "llama.cpp $version für $os-$arch: $out ($(du -h "$out" | cut -f1))"
}

case "${1:-}" in
    all) for p in linux-amd64 linux-arm64 darwin-amd64 darwin-arm64 windows-amd64 windows-arm64; do fetch "${p%-*}" "${p#*-}"; done ;;
    "") fetch "$(go env GOOS)" "$(go env GOARCH)" ;;
    *) fetch "$1" "${2:?Architektur fehlt}" ;;
esac
