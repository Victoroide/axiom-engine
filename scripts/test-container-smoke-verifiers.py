import io
import os
import signal
import subprocess
import tarfile
import tempfile
import unittest
from pathlib import Path


DOCKER = """#!/bin/bash
case "$1" in
  image)
    if [[ "$5" == '{{json .Config}}' ]]; then
      printf '{"Entrypoint":["/app/axiom-server"],"WorkingDir":"/app","Env":["PORT=8080"%s],"Healthcheck":{"Test":["CMD","/app/axiom-server","healthcheck"]}}\\n' "${SMOKE_FIXTURE_ENV:-}"
    else
      exit 2
    fi
    ;;
  top) printf 'PID COMMAND\\n42 axiom-server\\n' ;;
  cp) cat "$SMOKE_FIXTURE_DIR/app.tar" ;;
  run)
    [[ "${!#}" == mcp ]] || exit 2
    IFS= read -r request
    ;;
  inspect)
    [[ "$3" == '{{.State.Pid}} {{.Path}} {{len .Args}}' ]] || exit 2
    printf '42 /app/axiom-server 0\\n'
    ;;
  *) exit 2 ;;
esac
"""


class SmokeVerifierTests(unittest.TestCase):
    def setUp(self) -> None:
        directory = tempfile.TemporaryDirectory()
        self.addCleanup(directory.cleanup)
        self.scratch = Path(directory.name)
        docker = self.scratch / "docker"
        docker.write_text(DOCKER)
        docker.chmod(0o700)
        self.root = Path(__file__).resolve().parents[1]

    def run_verifier(self, function: str, **settings: str) -> subprocess.CompletedProcess[str]:
        command = ["bash", "-c", "source scripts/container-smoke.sh\n"
                   "smoke_dir=$SMOKE_FIXTURE_DIR\n" + function]
        env = dict(os.environ, PATH=f"{self.scratch}:{os.environ['PATH']}",
                   PYTHONOPTIMIZE="1", SMOKE_FIXTURE_DIR=str(self.scratch))
        env.update(settings)
        with subprocess.Popen(
            command,
            cwd=self.root,
            env=env,
            stdout=subprocess.PIPE,
            stderr=subprocess.PIPE,
            text=True,
            start_new_session=True,
        ) as process:
            try:
                stdout, stderr = process.communicate(timeout=10)
            except subprocess.TimeoutExpired:
                os.killpg(process.pid, signal.SIGKILL)
                process.communicate()
                self.fail(f"{function} did not exit after the Docker fixture completed")
        return subprocess.CompletedProcess(command, process.returncode, stdout, stderr)

    def test_mcp_rejects_early_eof_with_optimization(self) -> None:
        result = self.run_verifier("check_stdio")
        self.assertNotEqual(result.returncode, 0, result.stderr)
        self.assertIn("MCP stdout closed before the response", result.stderr)

    def check_image_contract(self, *extra_files: tuple[str, bytes, int], settings: str = "",
                             **changed_texts: bytes) -> subprocess.CompletedProcess[str]:
        texts = {"LICENSE": (self.root / "LICENSE").read_bytes(),
                 "THIRD_PARTY_LICENSES": b"\nGo standard library go1.2.3\n", **changed_texts}
        with tarfile.open(self.scratch / "app.tar", "w") as archive:
            for name, kind, mode in (
                (".", tarfile.DIRTYPE, 0o755),
                ("axiom-server", tarfile.REGTYPE, 0o755),
                *((name, tarfile.REGTYPE, 0o644) for name in texts),
                *extra_files,
            ):
                entry = tarfile.TarInfo(name)
                entry.type = kind
                entry.mode = mode
                text = texts.get(name, b"")
                entry.size = len(text)
                archive.addfile(entry, io.BytesIO(text))
        return self.run_verifier("name=fixture\ncheck_image_contract", SMOKE_FIXTURE_ENV=settings)

    def test_images_have_only_the_expected_files_and_settings(self) -> None:
        result = self.check_image_contract()
        self.assertEqual(result.returncode, 0, result.stderr)
        for files in ((("extra", tarfile.REGTYPE, 0o644),), (("libbaml_cffi.so", tarfile.REGTYPE, 0o644),)):
            with self.subTest(files=files):
                result = self.check_image_contract(*files)
                self.assertNotEqual(result.returncode, 0, result.stderr)
                self.assertIn("AssertionError", result.stderr)
        result = self.check_image_contract(settings=',"BAML_LOG=off"')
        self.assertNotEqual(result.returncode, 0, result.stderr)
        self.assertIn("AssertionError", result.stderr)

    def test_images_require_the_license_texts(self) -> None:
        for name in ("LICENSE", "THIRD_PARTY_LICENSES"):
            with self.subTest(name=name):
                result = self.check_image_contract(**{name: b"another text\n"})
                self.assertNotEqual(result.returncode, 0, result.stderr)
                self.assertIn("AssertionError", result.stderr)


if __name__ == "__main__":
    unittest.main()
