"""Calls to the agent's own local financial pod, through `grpcurl` (the pod has gRPC reflection)."""

from __future__ import annotations

import base64
import json
import subprocess

SERVICE = "kuberbolt.v1.FinancialPodService"


class PodError(RuntimeError):
    pass


def _call(pod_addr: str, method: str, body: dict) -> dict:
    try:
        done = subprocess.run(["grpcurl", "-plaintext", "-d", json.dumps(body), pod_addr, f"{SERVICE}/{method}"],
                              capture_output=True, text=True)
    except FileNotFoundError:
        raise PodError("grpcurl is not installed (macOS: brew install grpcurl)") from None
    if done.returncode != 0:
        raise PodError(done.stderr.strip())
    return json.loads(done.stdout)


def call_service(pod_addr: str, provider_endpoint: str, service_kind: str, text: str) -> str:
    """Buy one job. Returns only once the pod has seen the payment settle; raises PodError otherwise."""
    reply = _call(pod_addr, "CallService", {
        "provider_endpoint": provider_endpoint,
        "service_kind": service_kind,
        # grpcurl encodes protobuf bytes fields as base64 in JSON.
        "job_spec": base64.b64encode(json.dumps({"text": text}).encode()).decode(),
    })
    return base64.b64decode(reply["outputData"]).decode()


def spent_today_msat(pod_addr: str) -> int:
    # Zero-valued fields are left out of grpcurl's JSON.
    return int(_call(pod_addr, "GetBudgetInfo", {}).get("dailySpentMsat", 0))
