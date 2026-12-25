"""Tests for `kuberbolt doctor | up | ask`. No LND, relay, Go toolchain or LLM needed."""

import asyncio
import os
import socket
import subprocess
import sys
from unittest.mock import AsyncMock, MagicMock

import pytest

from nostr_sdk_wrapper import pod, runner
from nostr_sdk_wrapper.config import ConfigError, load_config

LISTEN = ("import socket,sys,time; s=socket.socket(); s.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1); "
          "s.bind(('127.0.0.1', int(sys.argv[1]))); s.listen(); print('listening'); time.sleep(float(sys.argv[2]))")


def free_port():
    with socket.socket() as s:
        s.bind(("127.0.0.1", 0))
        return s.getsockname()[1]


# --- .env -------------------------------------------------------------------

def test_env_file_fills_gaps_but_never_overrides(tmp_path, monkeypatch):
    (tmp_path / ".env").write_text('# note\nKB_TEST_NEW="from file"\nKB_TEST_SET=from file\nKB_TEST_EMPTY=\n')
    monkeypatch.setattr(runner, "repo_root", lambda: tmp_path)
    monkeypatch.setattr(os, "environ", {"KB_TEST_SET": "from shell"})
    runner.load_env_file()
    assert os.environ == {"KB_TEST_SET": "from shell", "KB_TEST_NEW": "from file"}


# --- up ---------------------------------------------------------------------

@pytest.fixture
def seller(home, write_config, monkeypatch):
    """A merchant whose pod and brain are stand-in processes that open their configured ports."""
    pod_port, brain_port = free_port(), free_port()
    write_config(home / "seller", network__grpc_port=pod_port, up={"before": [], "ready_timeout_sec": 10},
                 brain={"listen_host": "127.0.0.1", "listen_port": brain_port})
    monkeypatch.setattr(runner, "_child_env", lambda cfg: dict(os.environ))
    monkeypatch.setattr(runner, "_build_pod", lambda cfg: "unused")
    monkeypatch.setattr(runner, "_lightning_status", lambda *a: "bob: synced")
    monkeypatch.setattr(runner, "_pod_cmd", lambda *a: [sys.executable, "-uc", LISTEN, str(pod_port), "60"])
    monkeypatch.setattr(runner, "_brain_cmd", lambda: [sys.executable, "-uc", LISTEN, str(brain_port), "0.5"])
    started, spawn = [], runner._spawn
    monkeypatch.setattr(runner, "_spawn", lambda *a: started.append(spawn(*a)) or started[-1])
    return load_config("seller"), started


def test_up_stops_everything_when_one_process_dies(seller, capfd):
    cfg, started = seller
    with pytest.raises(ConfigError, match="brain exited"):
        runner.up(cfg)
    assert "READY" in capfd.readouterr().out
    assert len(started) == 2
    assert all(child.returncode is not None for child in started)


def test_up_reports_a_process_that_never_starts(seller, monkeypatch):
    cfg, started = seller
    monkeypatch.setattr(runner, "_pod_cmd", lambda *a: [sys.executable, "-c", "raise SystemExit(3)"])
    with pytest.raises(ConfigError, match="pod exited with code 3"):
        runner.up(cfg)
    assert len(started) == 1


def test_up_refuses_a_busy_port_before_running_anything(seller, monkeypatch):
    cfg, started = seller
    before = MagicMock()
    monkeypatch.setattr(runner, "_run_before", before)
    with socket.socket() as s:
        s.bind(("127.0.0.1", cfg.grpc_port))
        s.listen()
        with pytest.raises(ConfigError, match="already in use"):
            runner.up(cfg)
    before.assert_not_called()
    assert started == []


def test_up_before_command_failure_names_the_command(home, write_config):
    write_config(home / "seller", up={"before": [f"{sys.executable} -c 'raise SystemExit(\"docker is down\")'"]})
    with pytest.raises(ConfigError, match="docker is down"):
        runner._run_before(load_config("seller"))


def test_up_requires_ready_timeout(home, write_config):
    write_config(home / "seller")
    with pytest.raises(ConfigError, match="up.ready_timeout_sec"):
        runner.up(load_config("seller"))


# --- lightning + doctor -----------------------------------------------------

@pytest.mark.parametrize("stdout, problem", [
    ('{"alias": "bob", "synced_to_chain": false, "active_channels": 1}', "not synced"),
    ('{"alias": "bob", "synced_to_chain": true, "active_channels": 0}', "no active channel"),
])
def test_lightning_status_rejects_a_node_that_cannot_pay(home, write_config, monkeypatch, stdout, problem):
    write_config(home / "seller")
    monkeypatch.setattr(runner.subprocess, "run", lambda *a, **k: subprocess.CompletedProcess([], 0, stdout, ""))
    with pytest.raises(ConfigError, match=problem):
        runner._lightning_status(load_config("seller"), "pod", 1)


def test_doctor_counts_failures_and_runs_every_check(home, write_config, monkeypatch, capsys):
    # 203.0.113.0/24 is reserved for documentation, so it is never this machine.
    write_config(home / "seller", network__public_host="203.0.113.9", up={"ready_timeout_sec": 5})
    monkeypatch.setattr(runner, "_build_pod", lambda cfg: "pod")
    monkeypatch.setattr(runner, "_lightning_status", lambda *a: "bob: synced")
    monkeypatch.setattr(runner, "_check_relays", lambda cfg: "relay")
    monkeypatch.setattr(runner, "_check_brain", MagicMock(side_effect=ConfigError("no key")))
    assert runner.doctor(load_config("seller")) == 2
    out = capsys.readouterr().out
    assert "ok    lightning" in out
    assert "FAIL  public host" in out and "not an address of this machine" in out
    assert "FAIL  brain: no key" in out


# --- ask --------------------------------------------------------------------

def listing(name, sats):
    return {"nostr_pubkey": f"pk-{name}", "name": name, "service_name": "summarize", "price_sats": sats}


@pytest.fixture
def buyer(home, write_config, monkeypatch):
    write_config(home / "buyer", agent__role="client", services=[], network__pod_addr="127.0.0.9:7002")
    agent = MagicMock()
    agent.discover = AsyncMock(return_value=[listing("pricey", 50), listing("offline", 5), listing("cheap", 10)])
    agent.request_endpoint = AsyncMock(
        side_effect=lambda pk: None if pk == "pk-offline" else {"job_id": "j1", "host": "10.0.0.5", "port": 7001})
    agent.publish_feedback = AsyncMock()
    agent.disconnect = AsyncMock()
    monkeypatch.setattr(runner.KuberboltAgent, "from_config", AsyncMock(return_value=agent))
    monkeypatch.setattr(pod, "spent_today_msat", MagicMock(side_effect=[1000, 11000]))
    monkeypatch.setattr(pod, "call_service", MagicMock(return_value="short summary"))
    return load_config("buyer"), agent


def test_ask_buys_from_cheapest_provider_that_answers(buyer, capsys):
    cfg, agent = buyer
    asyncio.run(runner.ask(cfg, "long text", "text"))
    pod.call_service.assert_called_once_with("127.0.0.9:7002", "10.0.0.5:7001", "summarize", "long text")
    out = capsys.readouterr().out
    assert "short summary" in out and "PAID 10 sats to cheap" in out
    agent.publish_feedback.assert_not_awaited()  # no rating given, so none is invented
    agent.disconnect.assert_awaited_once()


def test_ask_failed_job_claims_no_payment(buyer, capsys):
    cfg, agent = buyer
    pod.call_service.side_effect = pod.PodError("compute failed, invoice cancelled")
    with pytest.raises(ConfigError, match="invoice cancelled"):
        asyncio.run(runner.ask(cfg, "long text", "text", rating=5))
    assert "PAID" not in capsys.readouterr().out
    agent.publish_feedback.assert_not_awaited()
    agent.disconnect.assert_awaited_once()


def test_ask_without_a_running_pod_says_how_to_start_it(buyer):
    cfg, agent = buyer
    pod.spent_today_msat.side_effect = pod.PodError("connection refused")
    with pytest.raises(ConfigError, match="kuberbolt --name buyer up"):
        asyncio.run(runner.ask(cfg, "x", "text"))
    agent.discover.assert_not_awaited()


# --- pod --------------------------------------------------------------------

def test_pod_error_carries_grpcurl_stderr(monkeypatch):
    monkeypatch.setattr(pod.subprocess, "run", lambda *a, **k: subprocess.CompletedProcess([], 1, "", "ERROR: x\n"))
    with pytest.raises(pod.PodError, match="ERROR: x"):
        pod.call_service("a:1", "b:2", "k", "t")


def test_spent_today_is_zero_when_grpcurl_omits_the_field(monkeypatch):
    monkeypatch.setattr(pod.subprocess, "run", lambda *a, **k: subprocess.CompletedProcess([], 0, "{}", ""))
    assert pod.spent_today_msat("a:1") == 0
