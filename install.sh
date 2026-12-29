#!/usr/bin/env bash
set -euo pipefail

case "$(uname -s)/$(uname -m)" in
    Linux/x86_64) arch=amd64 ;;
    Linux/aarch64 | Linux/arm64) arch=arm64 ;;
    *) echo "cliagent requires Linux AMD64 or ARM64. Use install.ps1 on Windows." >&2; exit 1 ;;
esac

base=https://github.com/fmotalleb/clirelay-companion/releases/latest/download
tmp=$(mktemp -d)
trap 'rm -rf -- "$tmp"' EXIT
cd "$tmp"
tmp=$PWD

curl --proto '=https' -fsSLO "$base/checksums.txt"
pattern="^[[:xdigit:]]{64}[[:space:]]+cliagent_[0-9]+\.[0-9]+\.[0-9]+_linux_${arch}\.tar\.gz$"
if ! read -r digest archive < <(grep -Em1 "$pattern" checksums.txt); then
    echo "No checksum found for Linux $arch." >&2
    exit 1
fi

curl --proto '=https' -fsSLO "$base/$archive"
printf '%s  %s\n' "$digest" "$archive" | sha256sum -c -
tar -xOzf "$archive" cliagent > cliagent
chmod 700 cliagent
./cliagent install-command
