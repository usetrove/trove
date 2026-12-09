import json
import re
import tomllib
from pathlib import Path

import pytest
import yaml

from trovebench.cli import main
from trovebench.defaults_gen import (CONTRADICTED, GO_MIN_COST_REDUCTION_PCT, GO_MIN_PAIRS, GO_SUCCESS_MARGIN_PTS, INCONCLUSIVE,
                                     SUPPORTED, DefaultsError, evaluate, evaluate_priors, generate, generate_all, single_item)

REPO = Path(__file__).resolve().parents[2]
SEED = (REPO / "bench" / "defaults_seed.toml").read_text(encoding="utf-8")

STUDY = {
    "id": "opt-sim", "title": "Optimizers (simulated)", "hypothesis": "the hooks save cost without hurting success",
    "primary_metric": "billed_cost_usd", "baseline_condition": "direct",
    "conditions": ["direct", "alone_noise_normalizer", "alone_duplicate_result_collapser", "hooks", "passthrough"], "tasks": "unused", "repeats": 3, "order_seed": 4,
    "efforts": ["low", "high"], "analysis": {"bootstrap_resamples": 1000, "bootstrap_seed": 2},
    "ship_rule": {"min_pairs": 30, "min_cost_reduction_pct": 5, "success_margin_pts": 5},
    "recommends": {
        "alone_noise_normalizer": {"rule_id": "repeat-reads-proven", "kind": "optimizer", "name": "hook_repeat_read"},
        "alone_duplicate_result_collapser": {"rule_id": "collapse-duplicates", "kind": "optimizer", "name": "duplicate_result_collapser",
                  "reason": "Sessions here repeat identical tool results about {repeat_reads} times (over {sessions} sessions)."},
        "hooks": {"rule_id": "x", "kind": "optimizer", "name": "hook_read_limit"},
        "passthrough": {"rule_id": "y", "kind": "optimizer", "name": "hook_quiet_commands"},
    },
}
EFFECTS = {"seed": 3, "base_cost_usd": 0.4, "noise_sd": 0.05, "pass_rate": {"default": 0.9, "hooks": 0.3},
           "cost_multiplier": {"alone_noise_normalizer": 0.8, "alone_duplicate_result_collapser": 0.85, "hooks": 0.8, "passthrough": 0.95}}


def run_study(tmp_path, study=STUDY, effects=EFFECTS, name="opt-sim"):
    tasks = tmp_path / "tasks"
    tasks.mkdir(exist_ok=True)
    for i in range(14):
        (tasks / f"t{i:02d}.yaml").write_text(yaml.safe_dump(dict(
            id=f"t{i:02d}", source="smoke", repo="r", base_commit="c", license="MIT", prompt="p", image="i",
            success_cmd="true", timeout_s=60)), encoding="utf-8")
    sp = tmp_path / f"{name}.yaml"
    sp.write_text(yaml.safe_dump(study), encoding="utf-8")
    ep = tmp_path / "effects.yaml"
    ep.write_text(yaml.safe_dump(effects), encoding="utf-8")
    batch = tmp_path / "2026-11-06" / name
    assert main(["prereg", str(sp)]) == 0
    assert main(["run", "--study", str(sp), "--tasks", str(tasks), "--batch", str(batch), "--simulate", str(ep)]) == 0
    # A simulated run records no real agent. Name one, as a real run's versions.json does, so a prior can say which
    # agent and version it was measured with; the simulated flag stays, so only allow_simulated reads it.
    vp = batch / "versions.json"
    v = json.loads(vp.read_text(encoding="utf-8"))
    vp.write_text(json.dumps({**v, "agent": "claude_code", "agent_version_pinned": "2.1.319"}), encoding="utf-8")
    return batch


@pytest.fixture(scope="module")
def batch(tmp_path_factory):
    return run_study(tmp_path_factory.mktemp("sim"))


def test_no_results_returns_the_seed_unchanged():
    text, priors, findings = generate(SEED, [])
    assert findings == []
    seed, got = tomllib.loads(SEED), tomllib.loads(text)
    assert got["rule"] == seed["rule"] and got["release"] == seed["release"] and got["min_sessions"] == seed["min_sessions"]
    assert tomllib.loads(priors) == {"version": 1}
    assert text.startswith("# GENERATED") and "Do not edit by hand" in text


def test_simulated_results_are_refused(batch):
    with pytest.raises(DefaultsError, match="simulated"):
        generate(SEED, [batch])


def test_findings_classify_supported_contradicted_inconclusive(batch):
    got = {f.name: f for f in evaluate(batch, allow_simulated=True)}
    assert got["hook_repeat_read"].status == SUPPORTED and got["duplicate_result_collapser"].status == SUPPORTED
    assert got["hook_read_limit"].status == CONTRADICTED
    assert got["hook_quiet_commands"].status == INCONCLUSIVE


def test_generation_upgrades_adds_and_removes(batch):
    text, priors, _ = generate(SEED, [batch], allow_simulated=True)
    d = tomllib.loads(text)
    rules = {r["name"]: r for r in d["rule"]}
    assert rules["hook_repeat_read"]["evidence"] == "benchmark" and rules["hook_repeat_read"]["source"].startswith("bench:opt-sim@")
    assert "hook_read_limit" not in rules                               # contradicted: removed
    assert rules["hook_quiet_commands"]["evidence"] == "none"           # inconclusive: stays a rule of thumb
    new = rules["duplicate_result_collapser"]
    assert new["evidence"] == "benchmark" and new["action"] == "shadow" and "{repeat_reads}" in new["reason"]
    assert d["release"] == "bench-2026-11-06"
    assert sum(r["evidence"] == "benchmark" for r in d["rule"]) == 2
    # Priors follow the conditions, not the recommends names: each single-optimizer condition that cleared the rule
    # gives its own optimizer's prior; the hooks bundle and passthrough give none.
    p = tomllib.loads(priors)["optimizers"]
    assert set(p) == {"noise_normalizer", "duplicate_result_collapser"}
    for v in p.values():                                                 # consistent with Go Prior.Supports and Prior.validate
        assert v["source"].startswith("bench:") and v["success_diff"] >= v["success_ci_low"]
        assert v["pairs"] >= GO_MIN_PAIRS and v["cost_ci_high"] <= -GO_MIN_COST_REDUCTION_PCT / 100
        assert v["success_ci_low"] >= -GO_SUCCESS_MARGIN_PTS / 100 and v["cost_ci_low"] <= v["cost_change"] <= v["cost_ci_high"]
    assert p["noise_normalizer"]["cost_change"] == pytest.approx(-0.2, abs=0.03)


def test_generation_is_deterministic(batch):
    assert generate(SEED, [batch], allow_simulated=True)[:2] == generate(SEED, [batch], allow_simulated=True)[:2]


def test_weak_registered_rule_is_never_enough(tmp_path):
    weak = {**STUDY, "ship_rule": {"min_pairs": 10, "min_cost_reduction_pct": 1, "success_margin_pts": 5}}
    b = run_study(tmp_path, study=weak)
    got = {f.name: f for f in evaluate(b, allow_simulated=True)}
    assert got["hook_repeat_read"].status == INCONCLUSIVE and "weaker" in got["hook_repeat_read"].why
    text, priors, _ = generate(SEED, [b], allow_simulated=True)
    assert all(r["evidence"] == "none" for r in tomllib.loads(text)["rule"]) and "optimizers" not in tomllib.loads(priors)


def test_edited_study_results_are_not_trusted(tmp_path):
    b = run_study(tmp_path)
    cfg = b / "config.used.yaml"
    cfg.write_text(cfg.read_text(encoding="utf-8").replace("repeats: 3", "repeats: 5"), encoding="utf-8")
    with pytest.raises(DefaultsError, match="no longer matches"):
        evaluate(b, allow_simulated=True)


def test_new_rule_without_a_reason_is_an_error(tmp_path):
    study = {**STUDY, "recommends": {"alone_duplicate_result_collapser": {"rule_id": "z", "kind": "optimizer", "name": "duplicate_result_collapser"}}}
    b = run_study(tmp_path, study=study)
    with pytest.raises(DefaultsError, match="reason"):
        generate(SEED, [b], allow_simulated=True)


def test_go_constants_match_the_python_mirror():
    src = (REPO / "internal" / "experiment" / "prior.go").read_text(encoding="utf-8")
    grab = lambda name: float(re.search(rf"{name}\s*=\s*([0-9.]+)", src).group(1))   # noqa: E731
    assert grab("ShipMinCostReduction") * 100 == GO_MIN_COST_REDUCTION_PCT
    assert grab("ShipSuccessMargin") * 100 == GO_SUCCESS_MARGIN_PTS
    assert grab("ShipMinPairs") == GO_MIN_PAIRS


def test_cli_refuses_simulated_results(batch, tmp_path, capsys):
    out = tmp_path / "d.toml"
    assert main(["defaults", "--results", str(batch), "--out", str(out), "--priors-out", str(tmp_path / "p.toml")]) == 2
    assert "simulated" in capsys.readouterr().err and not out.exists()


def test_a_prior_kind_never_writes_a_rule_and_cannot_rename_a_prior(tmp_path):
    # kind "prior" never becomes a recommender rule. Nor can it file one condition's result under another name:
    # the prior is named after what the condition changed (duplicate_result_collapser), never after `recommends`.
    study = {**STUDY, "recommends": {"alone_duplicate_result_collapser": {"rule_id": "cheaper-default", "kind": "prior", "name": "model_default"}}}
    b = run_study(tmp_path, study=study)
    defaults, priors, findings = generate(SEED, [b], allow_simulated=True)
    f = next(x for x in findings if x.name == "model_default")
    assert f.kind == "prior" and f.status == SUPPORTED
    assert "cheaper-default" not in defaults and "model_default" not in defaults
    assert "model_default" not in priors and "[optimizers.duplicate_result_collapser]" in priors


@pytest.mark.parametrize("cond,want", [
    ("alone_noise_normalizer", "noise_normalizer"),
    ("alone_hook_repeat_read", "hook_repeat_read"),
    ("alone_hook_output_dedup", "hook_output_dedup"),         # registers the MCP server, but changes one optimizer
    ("alone_verbosity_steer", "verbosity_steer"),
    ("alone_model_router", "model_router"),
    ("default_model", "model_default"),                       # the prior `trove optimize suggest` reads
])
def test_single_item_conditions_name_their_one_optimizer(cond, want):
    assert single_item(cond, "claude_code", "claude-haiku-5-5") == (want, "")


@pytest.mark.parametrize("cond,why", [
    ("trove_full", "bundle"), ("passthrough_plugin", "bundle"), ("hooks", "bundle"), ("all_safe", "bundle"),
    ("hooks_gateway", "bundle"), ("passthrough", "changes no optimizer"), ("task_scout", "feature"),
    ("profile_quick_fix", "feature"),
])
def test_bundles_and_non_optimizers_have_no_single_item(cond, why):
    name, reason = single_item(cond, "claude_code", "claude-haiku-5-5")
    assert name == "" and why in reason
    if why == "bundle":
        assert "rule 9" in reason


def test_alone_condition_writes_one_prior_with_agent_and_auth(batch):
    _, priors, _, pf = generate_all(SEED, [batch], allow_simulated=True)
    got = {f.condition: f for f in pf}
    nn = got["alone_noise_normalizer"]
    assert nn.written and nn.name == "noise_normalizer" and nn.source.startswith("bench:opt-sim@")
    v = tomllib.loads(priors)["optimizers"]["noise_normalizer"]
    assert set(v) == {"cost_change", "cost_ci_low", "cost_ci_high", "success_diff", "success_ci_low", "pairs", "source",
                      "agent", "agent_version", "auth"}
    assert (v["agent"], v["agent_version"], v["auth"]) == ("claude_code", "2.1.319", "api_key")
    assert v["pairs"] == nn.pairs and v["cost_change"] == pytest.approx(nn.cost_change)
    assert v["source"] == nn.source and v["success_ci_low"] == pytest.approx(nn.success_ci_low)


def test_bundle_condition_writes_no_prior_and_says_why(batch):
    _, priors, _, pf = generate_all(SEED, [batch], allow_simulated=True)
    hooks = next(f for f in pf if f.condition == "hooks")
    assert not hooks.written and hooks.name == "" and "bundle" in hooks.why and "rule 9" in hooks.why
    for item in ("hook_repeat_read", "hook_read_limit", "hook_quiet_commands"):
        assert f"[optimizers.{item}]" not in priors
    # Every left-out condition carries its reason, which the CLI prints.
    assert any(not f.written and "changes no optimizer" in f.why for f in evaluate_priors(batch, allow_simulated=True))


def test_subscription_auth_is_carried_and_unknown_auth_refused(tmp_path):
    b = run_study(tmp_path)
    vp = b / "versions.json"
    v = json.loads(vp.read_text(encoding="utf-8"))
    vp.write_text(json.dumps({**v, "auth": "subscription"}), encoding="utf-8")
    assert tomllib.loads(generate(SEED, [b], allow_simulated=True)[1])["optimizers"]["noise_normalizer"]["auth"] == "subscription"
    vp.write_text(json.dumps({**v, "auth": "oauth"}), encoding="utf-8")
    with pytest.raises(DefaultsError, match="auth"):
        evaluate_priors(b, allow_simulated=True)


def test_a_prior_needs_the_pinned_agent_version(tmp_path):
    b = run_study(tmp_path)
    vp = b / "versions.json"
    v = json.loads(vp.read_text(encoding="utf-8"))
    del v["agent_version_pinned"]
    vp.write_text(json.dumps(v), encoding="utf-8")
    nn = next(f for f in evaluate_priors(b, allow_simulated=True) if f.condition == "alone_noise_normalizer")
    assert not nn.written and "agent version" in nn.why
    assert "optimizers" not in tomllib.loads(generate(SEED, [b], allow_simulated=True)[1])


def test_published_launch_studies_give_no_prior():
    # launch-1 and launch-3 ran only bundles (passthrough_plugin, trove_full) against passthrough.
    dirs = [REPO / "bench" / "published" / n for n in ("launch-1", "launch-3")]
    _, priors, _, pf = generate_all(SEED, dirs)
    assert tomllib.loads(priors) == {"version": 1}
    assert pf and all(not f.written and "bundle" in f.why for f in pf)
    assert {f.condition for f in pf} == {"passthrough_plugin", "trove_full"}
    shipped = (REPO / "internal" / "experiment" / "priors.toml").read_text(encoding="utf-8")
    assert shipped == priors
