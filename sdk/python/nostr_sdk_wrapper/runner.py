"""`kuberbolt doctor | up | ask`: check, run and use one agent without hand-started processes.

`up` and `doctor` start the Go financial pod and the seller brain, so they need the
Kuberbolt repo checkout (an editable install: `pip install -e sdk/python`).
"""

from __future__ import annotations

import asyncio
import json
import os
import shlex
import shutil
import signal
import socket
import subprocess
import sys
import threading
import time
from concurrent.futures import ThreadPoolExecutor
from pathlib import Path

from . import pod
from .agent import KuberboltAgent
from .config import ConfigError, KuberboltConfig


def repo_root() -> Path | None:
    root = Path(__file__).resolve().parents[3]
    return root if (root / "agent-pod" / "financial-pod" / "go.mod").exists() else None


def load_env_file() -> None:
    """Load <repo>/.env (KUBERBOLT_AGENT, GOOGLE_API_KEY, ...). The real environment wins."""
    root = repo_root()
    if root is None or not (root / ".env").exists():
        return
    for line in (root / ".env").read_text().splitlines():
        key, sep, value = line.strip().partition("=")
        value = value.strip().strip("\"'")
        if sep and value and not key.startswith("#"):
            os.environ.setdefault(key.removeprefix("export ").strip(), value)


def _need_repo() -> Path:
    root = repo_root()
    if root is None:
        raise ConfigError("this command needs the Kuberbolt repo: run `pip install -e sdk/python` from a checkout")
    return root


def _ready_timeout(cfg: KuberboltConfig) -> int:
    return int(cfg.require((cfg.raw.get("up") or {}).get("ready_timeout_sec"), "up.ready_timeout_sec"))


def _brain_cmd() -> list[str]:
    return [sys.executable, "-m", "app.seller_agent"]


def _child_env(cfg: KuberboltConfig) -> dict[str, str]:
    root = _need_repo()
    paths = [str(root / "agent-pod" / "brain"), str(root / "sdk" / "python")]
    return {**os.environ, "KUBERBOLT_AGENT": cfg.agent_dir.name, "KUBERBOLT_HOME": str(cfg.agent_dir.parent),
            "PYTHONPATH": os.pathsep.join(paths), "PYTHONUNBUFFERED": "1"}


def _last_line(text: str) -> str:
    lines = text.strip().splitlines()
    return lines[-1] if lines else "no output"


def _build_pod(cfg: KuberboltConfig) -> Path:
    if shutil.which("go") is None:
        raise ConfigError("Go is not installed; the financial pod is built from source")
    binary = cfg.agent_dir / "financialpod"
    done = subprocess.run(["go", "build", "-o", str(binary), "./cmd/financialpod"],
                          cwd=_need_repo() / "agent-pod" / "financial-pod", capture_output=True, text=True)
    if done.returncode != 0:
        raise ConfigError(f"financial pod build failed:\n{done.stderr.strip()}")
    return binary


def _pod_cmd(cfg: KuberboltConfig, binary: Path) -> list[str]:
    return [str(binary), "--config", str(cfg.agent_dir / "config.yaml")]


def _lightning_status(cfg: KuberboltConfig, binary: Path, limit_sec: int) -> str:
    """One look at LND, using the pod's own client. Raises ConfigError unless it can pay or be paid."""
    done = subprocess.run([*_pod_cmd(cfg, binary), "--check", f"{limit_sec}s"], capture_output=True, text=True)
    if done.returncode != 0:
        raise ConfigError(_last_line(done.stderr))
    info = json.loads(done.stdout)
    if not info["synced_to_chain"]:
        raise ConfigError(f"LND {info['alias']} is not synced to the chain (regtest: mine a block)")
    if info["active_channels"] < 1:
        raise ConfigError(f"LND {info['alias']} has no active channel, so no payment can go through")
    return f"{info['alias']}: synced, {info['active_channels']} active channel(s)"


# --- doctor -----------------------------------------------------------------

def _check_public_host(cfg: KuberboltConfig) -> str:
    host = cfg.require(cfg.public_host, "network.public_host")
    try:
        with socket.socket(socket.AF_INET, socket.SOCK_DGRAM) as s:
            s.bind((host, 0))
    except OSError:
        raise ConfigError(f"network.public_host is {host}, which is not an address of this machine. "
                          "Buyers will be sent there. Use `auto`, unless a router forwards it here") from None
    return f"buyers will be sent to {host}:{cfg.grpc_port}"


def _check_relays(cfg: KuberboltConfig) -> str:
    async def report():
        agent = await KuberboltAgent.from_config(cfg)
        try:
            return await agent.is_connected(), await agent.connection_report()
        finally:
            await agent.disconnect()
    connected, statuses = asyncio.run(report())
    if not connected:
        raise ConfigError(f"no relay connected: {statuses}")
    return ", ".join(statuses)


def _check_brain(cfg: KuberboltConfig) -> str:
    done = subprocess.run([*_brain_cmd(), "--check"], env=_child_env(cfg), capture_output=True, text=True)
    if done.returncode != 0:
        raise ConfigError(_last_line(done.stderr))
    return _last_line(done.stdout)


def _check_grpcurl(_cfg: KuberboltConfig) -> str:
    path = shutil.which("grpcurl")
    if path is None:
        raise ConfigError("not installed (macOS: brew install grpcurl)")
    return path


def doctor(cfg: KuberboltConfig) -> int:
    """Check everything a paid call needs. Returns the number of failed checks."""
    timeout = _ready_timeout(cfg)
    checks = {"lightning": lambda c: _lightning_status(c, _build_pod(c), timeout), "relays": _check_relays}
    if cfg.role == "merchant":
        checks |= {"public host": _check_public_host, "brain": _check_brain}
    else:
        checks |= {"grpcurl": _check_grpcurl}

    failed = 0
    with ThreadPoolExecutor() as pool:
        for name, future in [(n, pool.submit(fn, cfg)) for n, fn in checks.items()]:
            try:
                print(f"ok    {name}: {future.result()}", flush=True)
            except Exception as e:
                failed += 1
                print(f"FAIL  {name}: {e}", flush=True)
    return failed


# --- up ---------------------------------------------------------------------

def _port_open(host: str, port: int) -> bool:
    try:
        with socket.create_connection((host, port), timeout=1):
            return True
    except OSError:
        return False


def _run_before(cfg: KuberboltConfig) -> None:
    for command in (cfg.raw.get("up") or {}).get("before") or []:
        print(f"[up] {command}", flush=True)
        done = subprocess.run(shlex.split(command), capture_output=True, text=True)
        if done.returncode != 0:
            raise ConfigError(f"`{command}` failed: {(done.stderr or done.stdout).strip()}")


def _wait_lightning(cfg: KuberboltConfig, binary: Path, timeout: int) -> str:
    deadline = time.monotonic() + timeout
    while True:
        try:
            return _lightning_status(cfg, binary, timeout)
        except ConfigError as e:
            if time.monotonic() > deadline:
                raise ConfigError(f"lightning not ready after {timeout}s: {e}") from None
        time.sleep(1)


def _spawn(tag: str, cmd: list[str], env: dict[str, str]) -> subprocess.Popen:
    # Own session: Ctrl+C reaches only us, so we stop the children in order.
    child = subprocess.Popen(cmd, env=env, stdout=subprocess.PIPE, stderr=subprocess.STDOUT,
                             text=True, errors="replace", start_new_session=True)

    def pump():
        for line in child.stdout:
            print(f"[{tag}] {line}", end="", flush=True)
    threading.Thread(target=pump, daemon=True).start()
    return child


def _wait_port(tag: str, child: subprocess.Popen, host: str, port: int, timeout: int) -> None:
    deadline = time.monotonic() + timeout
    while not _port_open(host, port):
        if child.poll() is not None:
            raise ConfigError(f"{tag} exited with code {child.returncode}; its log is above")
        if time.monotonic() > deadline:
            raise ConfigError(f"{tag} did not open port {port} within {timeout}s")
        time.sleep(0.2)


def _on_sigterm(*_):
    raise KeyboardInterrupt


def up(cfg: KuberboltConfig) -> None:
    """Run this agent in the foreground until Ctrl+C, or until one of its processes dies."""
    timeout = _ready_timeout(cfg)
    # (tag, command, host, port); the pod's binary path is filled in once it is built.
    services = [("pod", None, "127.0.0.1", cfg.grpc_port)]
    if cfg.role == "merchant":
        services.append(("brain", _brain_cmd(), cfg.require(cfg.brain.get("listen_host"), "brain.listen_host"),
                         int(cfg.require(cfg.brain.get("listen_port"), "brain.listen_port"))))
    for tag, _, host, port in services:
        if _port_open(host, port):
            raise ConfigError(f"port {port} ({tag}) is already in use: is this agent already running?")

    _run_before(cfg)
    binary = _build_pod(cfg)
    print("[up] waiting for lightning", flush=True)
    print(f"[up] lightning {_wait_lightning(cfg, binary, timeout)}", flush=True)

    signal.signal(signal.SIGTERM, _on_sigterm)
    children: list[tuple[str, subprocess.Popen]] = []
    try:
        for tag, cmd, host, port in services:
            child = _spawn(tag, cmd or _pod_cmd(cfg, binary), _child_env(cfg))
            children.append((tag, child))
            _wait_port(tag, child, host, port, timeout)
        print(f"[up] READY: {cfg.name} is running. Ctrl+C stops it.", flush=True)
        while True:
            for tag, child in children:
                if child.poll() is not None:
                    raise ConfigError(f"{tag} exited with code {child.returncode}; stopping")
            time.sleep(0.5)
    finally:
        for _, child in reversed(children):
            child.terminate()
        try:
            for _, child in children:
                child.wait()
        except KeyboardInterrupt:  # a second Ctrl+C: don't wait for a clean stop
            for _, child in children:
                child.kill()


# --- ask --------------------------------------------------------------------

async def ask(cfg: KuberboltConfig, text: str, category: str, max_sats: int | None = None,
              rating: int | None = None) -> None:
    """Buy one job: cheapest listing first, skipping providers that don't answer. No LLM involved."""
    if cfg.role != "client":
        raise ConfigError(f"{cfg.agent_dir / 'config.yaml'}: agent.role must be 'client' to buy a service")
    pod_addr = cfg.require(cfg.pod_addr, "network.pod_addr")
    try:
        before = pod.spent_today_msat(pod_addr)
    except pod.PodError as e:
        raise ConfigError(f"no financial pod at {pod_addr}; start it with "
                          f"`kuberbolt --name {cfg.agent_dir.name} up` ({_last_line(str(e))})") from None

    agent = await KuberboltAgent.from_config(cfg)
    try:
        listings = [p for p in await agent.discover(category, price_max=max_sats) if p["price_sats"]]
        if not listings:
            raise ConfigError(f"no provider found for category {category!r}")
        for p in sorted(listings, key=lambda p: p["price_sats"]):
            print(f"asking {p['name']} ({p['service_name']}, listed at {p['price_sats']} sats)", flush=True)
            endpoint = await agent.request_endpoint(p["nostr_pubkey"])
            if endpoint is not None:
                break
            print("  no answer, trying the next provider", flush=True)
        else:
            raise ConfigError("providers are listed, but none answered: is the seller running?")

        print(f"paying through {pod_addr}", flush=True)
        try:
            output = pod.call_service(pod_addr, f"{endpoint['host']}:{endpoint['port']}", p["service_name"], text)
        except pod.PodError as e:
            raise ConfigError(f"the job failed: {e}") from None
        paid = (pod.spent_today_msat(pod_addr) - before) / 1000
        print(f"\n{output}\n\nPAID {paid:g} sats to {p['name']}, payment settled, job {endpoint['job_id']}")
        if rating is not None:
            await agent.publish_feedback(p["nostr_pubkey"], endpoint["job_id"], "", rating)
            print(f"feedback published: {rating}")
    finally:
        await agent.disconnect()
