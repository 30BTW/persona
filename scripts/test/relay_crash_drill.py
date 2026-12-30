#!/usr/bin/env python3
"""Rehearse managers stopped while they deliver messages, on a disposable Postgres (nothing of a real Persona is used).

    python3 scripts/test/relay_crash_drill.py [--run REGEX] [--short] [--keep] [-- extra go test arguments]
    python3 scripts/test/relay_crash_drill.py --prove   the drill notices a check or a save that is taken out

It makes its own directory, HOME, PERSONA_HOME and Postgres on a free loopback port, runs
server/internal/assistant/relayfold/integration there, and stops only the processes it started, by their ids. The full
run takes about 18 minutes; the ordinary Go tests run a short part of it, as --short does.
"""
import argparse
import json
import os
from pathlib import Path
import secrets
import shutil
import signal
import socket
import subprocess
import sys
import tempfile
import time

sys.dont_write_bytecode = True
from server_test_env import clean_environment  # noqa: E402

ROOT = Path(__file__).resolve().parents[2]
PACKAGE = "./internal/assistant/relayfold/integration"
ASSISTANT = ROOT / "server/internal/assistant"
# Each takes one safeguard out of a copy of the product, compiled in its place (go test -overlay; the checkout is not
# touched): what is out, the file, the text, what stands there instead, the drills that must notice, what they say.
PROOFS = [
    ("the look in the transcript before a second try", "relay_once.go",
     "func (s *Service) scanRelayWithin(ctx context.Context, machine, to string, msg *relayMsg, leader ...string) (bool, error) {\n",
     "func (s *Service) scanRelayWithin(ctx context.Context, machine, to string, msg *relayMsg, leader ...string) (bool, error) {\n\tif to != \"\" {\n\t\treturn false, nil\n\t}\n",
     "TestMatrix/(approval|message)/2b", "arrived 2 time(s), today it is 1"),
    ("the save of a try before it is sent", "conversation/relay/change.go",
     "\td.replace(to, 0, now)\n\tif err := d.queues.Save(); err != nil {\n", "\td.replace(to, 0, now)\n\tif err := error(nil); err != nil {\n",
     "TestMatrix/(approval|message)/2b", "arrived 2 time(s), today it is 1"),
    ("the save of an approval result in the queue", "conversation/relay/enqueue.go",
     "\tif b.Save() != nil {\n\t\tsetQueue(b, queue)\n\t\treturn false, false\n", "\tif false {\n\t\tsetQueue(b, queue)\n\t\treturn false, false\n",
     "TestUnsavedApprovalIsLost", "arrived 0 time(s), today it is 1"),
    ("the wording of a second send, which asks for no retry", "approvaldurable_wire.go",
     "\t\tmsg.Text = approvaldurable.RepeatedResultText(id, msg.Text, msg.Continuation)\n", "",
     "TestContinuationArrivesTwice", "arrived 2 time(s), today it is 1"),
]


def free_port():
    with socket.socket() as s:
        s.bind(("127.0.0.1", 0))
        return s.getsockname()[1]


def postgres_bin():
    found = shutil.which("initdb")
    homes = [Path(found).resolve().parent] if found else sorted(Path("/usr/lib/postgresql").glob("*/bin"), reverse=True)
    for home in homes:
        if (home / "postgres").is_file() and (home / "initdb").is_file():
            return home
    sys.exit("relay crash drill: needs a local PostgreSQL server (initdb, postgres)")


def prove(work, test, env):
    missed = 0
    for n, (what, name, text, instead, drills, says) in enumerate(PROOFS):
        source = (ASSISTANT / name).read_text()
        if source.count(text) != 1:
            print(f"MISSED\t{what}: {name} no longer has the text to take out")
            missed += 1
            continue
        changed, overlay = work / f"proof{n}.go", work / f"proof{n}.json"
        changed.write_text(source.replace(text, instead))
        overlay.write_text(json.dumps({"Replace": {str(ASSISTANT / name): str(changed)}}))
        run = [*test, "-run", drills, PACKAGE]
        whole = subprocess.run(run, cwd=ROOT / "server", env=env, capture_output=True, text=True)
        without = subprocess.run([*run[:-1], "-overlay", str(overlay), PACKAGE], cwd=ROOT / "server", env=env, capture_output=True, text=True)
        noticed = whole.returncode == 0 and without.returncode != 0 and says in without.stdout
        missed += not noticed
        print(("NOTICED" if noticed else "MISSED") + f"\twithout {what}: with it exit {whole.returncode}, without it exit {without.returncode}")
        print("".join("\t" + line.strip() + "\n" for line in without.stdout.splitlines() if "CHANGED" in line), end="", flush=True)
        if not noticed:
            print(whole.stdout[-2000:], without.stdout[-3000:], without.stderr[-2000:])
    return missed


def main():
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    parser.add_argument("--run", default=".", help="which drills to run, as go test -run")
    parser.add_argument("--prove", action="store_true", help="take safeguards out one at a time: the drill has to fail")
    parser.add_argument("--fast", action="store_true", help="leave out the drills that build and kill the real program")
    parser.add_argument("--short", action="store_true", help="only the part the ordinary Go tests run")
    parser.add_argument("--keep", action="store_true", help="keep the directory (logs, database)")
    parser.add_argument("rest", nargs="*", help="more go test arguments, after --")
    args = parser.parse_args()
    if args.prove and args.short:
        parser.error("--prove needs drills that --short leaves out")

    go = lambda name: subprocess.run(["go", "env", name], capture_output=True, text=True, check=True, cwd=ROOT / "server").stdout.strip()  # noqa: E731
    caches = {name: go(name) for name in ("GOCACHE", "GOMODCACHE", "GOPATH", "GOPROXY", "GONOSUMDB", "GOFLAGS", "GOPRIVATE")}
    pg = postgres_bin()
    work = Path(tempfile.mkdtemp(prefix="relay-drill-"))
    port, password = free_port(), secrets.token_hex(16)
    home = work / "home"
    home.mkdir()
    env = clean_environment(os.environ)
    env.update({k: v for k, v in caches.items() if v})
    env.update(HOME=str(home), PERSONA_HOME=str(home / ".persona"), TMPDIR=str(work),
               GOMAXPROCS="8", GOMEMLIMIT="12GiB", DRILL_FULL="0" if args.short else "1")
    server = None
    signal.signal(signal.SIGTERM, lambda *_: sys.exit(143))  # so that a stopped drill still cleans up
    try:
        secret = work / "pg-password"
        secret.touch(0o600)
        secret.write_text(password + "\n")
        data = work / "pg"
        subprocess.run([pg / "initdb", "-D", data, "-U", "drill", "--auth=scram-sha-256", "--pwfile", secret, "--no-locale",
                        "--encoding=UTF8"], env=env, check=True, stdout=subprocess.DEVNULL)
        with (work / "postgres.log").open("wb") as log:
            server = subprocess.Popen([pg / "postgres", "-D", data, "-h", "127.0.0.1", "-p", str(port), "-k", "",
                                       "-c", "max_connections=400"], env=env, stdout=log, stderr=log)
        for _ in range(200):
            if subprocess.run([pg / "pg_isready", "-q", "-h", "127.0.0.1", "-p", str(port), "-U", "drill"], env=env).returncode == 0:
                break
            if server.poll() is not None:
                sys.exit("relay crash drill: Postgres did not start: " + (work / "postgres.log").read_text())
            time.sleep(0.1)
        env["PERSONA_TEST_DATABASE_URL"] = f"postgres://drill:{password}@127.0.0.1:{port}/postgres?sslmode=disable&passfile="
        test = ["nice", "-n", "10", "go", "test", "-count=1", "-p", "4", "-parallel", "4", "-timeout", "60m"]
        if args.prove:
            return prove(work, test, env)
        if not (args.fast or args.short):  # the drills that kill the real program
            program = work / "personad"
            subprocess.run(["nice", "-n", "10", "go", "build", "-o", program, "./cmd/personad"], cwd=ROOT / "server",
                           env=dict(env, CGO_ENABLED="0"), check=True)
            env["DRILL_PERSONAD"] = str(program)
        return subprocess.run([*test, "-run", args.run, *args.rest, PACKAGE], cwd=ROOT / "server", env=env).returncode
    finally:
        if server and server.poll() is None:
            server.send_signal(signal.SIGINT)
            try:
                server.wait(20)
            except subprocess.TimeoutExpired:
                server.kill()
                server.wait()
        if args.keep:
            print("kept:", work)
        else:
            shutil.rmtree(work, ignore_errors=True)


if __name__ == "__main__":
    sys.exit(main())
