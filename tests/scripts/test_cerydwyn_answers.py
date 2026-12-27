# SPDX-License-Identifier: GPL-3.0-or-later
# Copyright (c) 2026 Stevie Bellis.
"""tomb/cerydwyn: one firing alert is analysed once, and a run that got no
answer or found directories missing does not pass."""
import importlib.util
import io
import json
import pathlib
import sys
import urllib.request

import pytest

ROOT = pathlib.Path(__file__).resolve().parents[2]


@pytest.fixture
def load(monkeypatch, tmp_path):
    monkeypatch.setenv("CERYDWYN_ROOT", str(tmp_path / "c"))
    monkeypatch.setenv("GRIMOIRE_ROOT", str(tmp_path / "g"))
    monkeypatch.setenv("EXPORT_DIR", str(tmp_path / "x"))
    monkeypatch.delenv("OLLAMA_URL", raising=False)

    def _load(name):
        spec = importlib.util.spec_from_file_location(name.replace("-", "_"), ROOT / "tomb/cerydwyn" / f"{name}.py")
        mod = importlib.util.module_from_spec(spec)
        spec.loader.exec_module(mod)
        return mod
    return _load


def test_a_firing_alert_is_analysed_once(load, monkeypatch, tmp_path):
    mod = load("cerydwyn-daemon")
    values = iter(["1e+00", "2e+00", "3e+00"])
    began = ["2026-12-01T00:00:00Z"]

    def alerts(*_a, **_k):
        body = {"data": {"alerts": [{"state": "firing", "labels": {"alertname": "X"},
                                     "activeAt": began[0], "value": next(values)}]}}
        return io.BytesIO(json.dumps(body).encode())

    asked = []
    monkeypatch.setattr(urllib.request, "urlopen", alerts)
    monkeypatch.setattr(mod, "query_ollama", lambda prompt, _s="": asked.append(prompt) or "analysis")
    watcher = mod.AlertWatcher(mod.ProcessedTracker(str(tmp_path / "p.json")))
    watcher.scan()
    watcher.scan()
    assert len(asked) == 1
    began[0] = "2026-12-02T00:00:00Z"  # it stopped and fires again
    watcher.scan()
    assert len(asked) == 2


def test_a_write_cut_short_keeps_the_record(load, monkeypatch, tmp_path):
    mod = load("cerydwyn-daemon")
    db = tmp_path / "p.json"
    mod.ProcessedTracker(str(db)).mark_processed("crashes", "a")

    def cut(_obj, f, **_k):
        f.write("{")
        raise OSError("disk full")

    monkeypatch.setattr(mod.json, "dump", cut)
    with pytest.raises(OSError):
        mod.ProcessedTracker(str(db)).mark_processed("crashes", "b")
    assert mod.ProcessedTracker(str(db)).is_processed("crashes", "a")


def test_a_named_config_that_is_not_there_stops_the_daemon(load, monkeypatch, tmp_path):
    mod = load("cerydwyn-daemon")
    monkeypatch.setattr(mod.CerydwynDaemon, "run", lambda _self: None)
    monkeypatch.setattr(sys, "argv", ["d", "--config", str(tmp_path / "none.json")])
    with pytest.raises(SystemExit):
        mod.main()


def test_missing_directories_fail_the_harness(load, tmp_path):
    mod = load("cerydwyn-test")
    (tmp_path / "c/prompts").mkdir(parents=True)
    assert not mod.run_test("dirs", mod.test_cerydwyn_directories).passed


def test_a_batch_without_answers_fails(load, monkeypatch, tmp_path):
    mod = load("cerydwyn-tui")
    q = tmp_path / "q"
    q.write_text("one\n")
    monkeypatch.setattr(mod, "query_ollama", lambda *_a, **_k: "an answer")
    mod.run_batch_mode(str(q))
    monkeypatch.setattr(mod, "query_ollama", lambda *_a, **_k: "[ERROR] Ollama query failed: x")
    with pytest.raises(SystemExit) as e:
        mod.run_batch_mode(str(q))
    assert e.value.code == 1
    q.write_text("# nothing\n")
    with pytest.raises(SystemExit):
        mod.run_batch_mode(str(q))
