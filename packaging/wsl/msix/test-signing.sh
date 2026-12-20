#!/bin/sh
# Exercise Windows SDK signing in WSL without installing a certificate.
set -eu
umask 077
[ "$#" -eq 1 ] || { echo "usage: $0 UNSIGNED.msix" >&2; exit 2; }
for tool in osslsigncode openssl python3 powershell.exe wslpath; do
    command -v "$tool" >/dev/null || { echo "Missing tool: $tool" >&2; exit 1; }
done
sdk=$(powershell.exe -NoProfile -NonInteractive -Command '
    $ErrorActionPreference = "Stop"
    $tool = Get-Command signtool.exe -CommandType Application -ErrorAction SilentlyContinue
    if ($tool) { $tool.Source; exit }
    $sdk = Join-Path ${env:ProgramFiles(x86)} "Windows Kits\10\bin"
    (Get-ChildItem "$sdk\10.*\x64\signtool.exe" |
        Sort-Object { [version]$_.Directory.Parent.Name } -Descending |
        Select-Object -First 1).FullName' | tr -d '\r\n')
[ -n "$sdk" ] || { echo "Windows SDK SignTool not found" >&2; exit 1; }
tool=$(wslpath -u "$sdk")
work=$(mktemp -d /tmp/incus-msix-sign.XXXXXXXX)
trap 'rm -rf -- "$work"' EXIT
trap 'exit 1' HUP INT TERM
cp -- "$1" "$work/test.msix"
cd "$work"
openssl req -x509 -newkey rsa:2048 -nodes -days 1 -subj /CN=Wei \
    -addext basicConstraints=critical,CA:FALSE -addext keyUsage=critical,digitalSignature \
    -addext extendedKeyUsage=codeSigning -keyout key.pem -out cert.pem 2>request.log ||
    { cat request.log >&2; exit 1; }
openssl pkcs12 -export -inkey key.pem -in cert.pem -out test.pfx -passout pass:
"$tool" sign /fd SHA256 /f "$(wslpath -w "$work/test.pfx")" "$(wslpath -w "$work/test.msix")"
hash=$(openssl x509 -in cert.pem -noout -fingerprint -sha256 | cut -d= -f2 | tr -d :)
verify() {
    osslsigncode verify -CAfile cert.pem -require-leaf-hash "sha256:$hash" -in test.msix
}
verify
# Flip one byte inside the compressed launcher, keeping the ZIP directory intact.
python3 - <<'PY'
import struct
import zipfile
with zipfile.ZipFile('test.msix') as archive:
    entry = archive.getinfo('launcher.exe')
with open('test.msix', 'r+b') as f:
    f.seek(entry.header_offset + 26)
    name, extra = struct.unpack('<HH', f.read(4))
    offset = f.tell() + name + extra + entry.compress_size // 2
    f.seek(offset)
    byte = f.read(1)[0]
    f.seek(offset)
    f.write(bytes([byte ^ 1]))
PY
if verify >tampered.log 2>&1; then
    echo "Modified package accepted" >&2
    exit 1
fi
if ! grep -qi 'mismatch' tampered.log; then
    cat tampered.log >&2
    echo "Expected a signature hash mismatch" >&2
    exit 1
fi
echo "Modified package rejected with a signature hash mismatch"
