"""Append a verified development MSIX to the x64 GUI bootstrapper."""

import hashlib
import os
from pathlib import Path
import shutil
import subprocess
import sys
import tempfile
import xml.etree.ElementTree as ET
import zipfile


def bundle(package: Path, output: Path) -> None:
    if output.exists():
        raise SystemExit(f"Refusing to overwrite {output}")
    with zipfile.ZipFile(package) as archive:
        manifest = ET.fromstring(archive.read("AppxManifest.xml"))
        identity = manifest.find("{*}Identity")
        app = manifest.find("{*}Applications/{*}Application")
        if (
            identity is None
            or identity.get("Name") != "Wei.Spike.Dev"
            or identity.get("Publisher") != "CN=Wei, OID.2.25.311729368913984317654407730594956997722=1"
            or identity.get("ProcessorArchitecture") != "x64"
            or app is None
            or app.get("Id") != "Launcher"
            or app.get("Executable") != "launcher.exe"
            or "AppxSignature.p7x" in archive.namelist()
        ):
            raise SystemExit("Expected the unsigned x64 wei development launcher")

    with tempfile.TemporaryDirectory(dir=output.parent) as work, package.open("rb") as src:
        digest = hashlib.file_digest(src, "sha256").hexdigest()
        size = os.fstat(src.fileno()).st_size
        exe = Path(work) / output.name
        subprocess.run(
            [
                os.environ.get("GO", "go"), "build", "-trimpath",
                "-ldflags", f"-H=windowsgui -X main.payloadSize={size} -X main.payloadSHA256={digest}",
                "-o", str(exe), "./packaging/wsl/msix/bootstrap",
            ],
            env=dict(os.environ, GOOS="windows", GOARCH="amd64", CGO_ENABLED="0"),
            check=True,
        )
        src.seek(0)
        with exe.open("ab") as dst:
            shutil.copyfileobj(src, dst, 1024 * 1024)
        subprocess.run([str(exe.resolve()), "--verify"], check=True)
        os.link(exe, output)
        print(f"Verified {output} with embedded {package.name}")


if __name__ == "__main__":
    bundle(Path(sys.argv[1]), Path(sys.argv[2]))
