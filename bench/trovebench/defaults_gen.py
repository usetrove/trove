"""Generate the recommender's bundled defaults (and the experiment priors) from benchmark results.

The output is a pure function of two inputs: the seed rules (bench/defaults_seed.toml, evidence
"none") and the result folders passed in. Nothing is written by hand. A rule becomes
evidence = "benchmark" only when a pre-registered study's pooled result clears the ship rule and no
effort level contradicts it; a rule the results contradict is dropped. Simulated and fake-agent
results are refused outright.

Priors (internal/experiment/priors.toml) come only from a condition that changes one thing against the
baseline: alone_<optimizer>, alone_<hook> or default_model (the prior `model_default`). A bundle such as
trove_full or passthrough_plugin measures several optimizers at once, so its result is no one optimizer's
prior (PRINCIPLES.md rule 9): it is reported, with the reason, and written nowhere.
"""

from __future__ import annotations

import csv
import json
import re
from dataclasses import dataclass
from pathlib import Path

try:
    import tomllib
except ModuleNotFoundError:  # Python 3.10
    import tomli as tomllib

from .conditions import ConditionError, parse_condition
from .study import StudyError, load_study
from .studyreport import ALL, ship_rule_for

SUPPORTED = "supported"
CONTRADICTED = "contradicted"
INCONCLUSIVE = "inconclusive"
# Mirrors internal/experiment/prior.go (ShipMinCostReduction, ShipSuccessMargin, ShipMinPairs); a test keeps them in sync.
GO_MIN_COST_REDUCTION_PCT = 5.0
GO_SUCCESS_MARGIN_PTS = 5.0
GO_MIN_PAIRS = 30
# Mirrors internal/experiment/prior.go (AuthAPIKey, AuthSubscription).
AUTHS = ("api_key", "subscription")
# The lab runs only on the operator's API key (bench/tests/test_no_subscription_login.py), so a result folder
# that does not say otherwise was measured with one.
LAB_AUTH = "api_key"


class DefaultsError(ValueError):
    pass


@dataclass(frozen=True)
class Finding:
    condition: str
    rule_id: str
    kind: str
    name: str
    reason: str          # template for a rule that has no seed entry
    status: str
    why: str
    source: str
    study_id: str
    results_dir: str
    pairs: int
    cost_change: float   # fractions, as priors.toml wants them
    cost_ci: tuple[float, float]
    success_diff: float
    success_ci_low: float


@dataclass(frozen=True)
class PriorFinding:
    """What one non-baseline condition of a study contributes to priors.toml."""
    condition: str
    name: str            # the one optimizer the condition changes; "" for a bundle or a condition that changes none
    written: bool
    why: str
    source: str
    results_dir: str
    agent: str
    agent_version: str
    auth: str
    pairs: int = 0
    cost_change: float = 0.0
    cost_ci: tuple[float, float] = (0.0, 0.0)
    success_diff: float = 0.0
    success_ci_low: float = 0.0


def single_item(condition: str, agent: str, route_to: str = "") -> tuple[str, str]:
    """(name, "") when the condition changes exactly one optimizer against the baseline, else ("", why not)."""
    try:
        c = parse_condition(condition, agent, route_to)
    except ConditionError as e:
        return "", f"it is not a condition this version of the lab knows ({e})"
    if c.feature:
        return "", f"it installs a Trove feature ({c.feature}), not an optimizer, and priors.toml holds optimizers only"
    items = sorted(set(c.on) | set(c.hooks_on) | ({"model_default"} if c.model else set()))
    if not items:
        return "", "it changes no optimizer against the baseline"
    if len(items) > 1:
        return "", (f"it is a bundle of {len(items)} items ({', '.join(items)}); a bundle's result is not any one "
                    "optimizer's prior (PRINCIPLES.md rule 9)")
    return items[0], ""


def _read_csv(path: Path) -> list[dict]:
    with open(path, encoding="utf-8", newline="") as f:
        return list(csv.DictReader(f))


def _load(results_dir: Path, allow_simulated: bool):
    lock_p, cfg_p, ver_p, cmp_p = (results_dir / n for n in ("study.lock.json", "config.used.yaml", "versions.json", "comparisons.csv"))
    missing = [p.name for p in (lock_p, cfg_p, ver_p, cmp_p) if not p.exists()]
    if missing:
        raise DefaultsError(f"{results_dir} is not a finished study folder (missing {', '.join(missing)}).")
    lock = json.loads(lock_p.read_text(encoding="utf-8"))
    versions = json.loads(ver_p.read_text(encoding="utf-8"))
    if (versions.get("simulated") or versions.get("fake_agent")) and not allow_simulated:
        raise DefaultsError(f"{results_dir} comes from simulated or fake-agent runs. Defaults are only generated from real measurements.")
    try:
        study = load_study(cfg_p)
    except StudyError as e:
        raise DefaultsError(str(e)) from e
    if study.sha256 != lock.get("study_sha256"):
        raise DefaultsError(f"{results_dir}: the study file no longer matches the hash locked at registration, so these results are not trusted.")
    rule = ship_rule_for(study)
    strict = (rule.min_cost_reduction_pct >= GO_MIN_COST_REDUCTION_PCT and rule.success_margin_pts <= GO_SUCCESS_MARGIN_PTS
              and rule.min_pairs >= GO_MIN_PAIRS)
    source = f"bench:{study.id}@{lock['study_sha256'][:12]}"
    where = f"{results_dir.resolve().parent.name}/{results_dir.resolve().name}"
    return study, versions, _read_csv(cmp_p), strict, source, where


def _classify(rows: list[dict], cond: str, strict: bool) -> tuple[str, str, dict]:
    """(status, why, numbers) for one condition's pooled comparison."""
    mine = [r for r in rows if r["condition"] == cond]
    pooled = next((r for r in mine if r["effort"] == ALL), None)
    if pooled is None:
        return INCONCLUSIVE, "no pooled comparison was produced", dict(pairs=0, cost_change=0.0, cost_ci=(0.0, 0.0),
                                                                        success_diff=0.0, success_ci_low=0.0)
    nums = dict(pairs=int(pooled["n_pairs"]), cost_change=float(pooled["rule_cost_change_pct"]) / 100,
                cost_ci=(float(pooled["rule_cost_ci_lo"]) / 100, float(pooled["rule_cost_ci_hi"]) / 100),
                success_diff=float(pooled["rule_success_diff_pts"]) / 100, success_ci_low=float(pooled["rule_success_ci_lo"]) / 100)
    bad_levels = [r["effort"] for r in mine if r["effort"] != ALL and r["verdict"] == "dont_ship"]
    if pooled["verdict"] == "dont_ship":
        status, why = CONTRADICTED, "the pooled result is a registered 'don't ship'"
    elif pooled["verdict"] != "ship":
        status, why = INCONCLUSIVE, f"the pooled verdict is {pooled['verdict']}"
    elif not strict:
        status, why = INCONCLUSIVE, ("the study's registered rule is weaker than the one Trove enforces "
                                     f"({GO_MIN_COST_REDUCTION_PCT:g}% reduction, {GO_SUCCESS_MARGIN_PTS:g}-point margin, {GO_MIN_PAIRS} pairs)")
    elif bad_levels:
        status, why = INCONCLUSIVE, f"the effect is contradicted at effort level(s) {', '.join(bad_levels)}"
    else:
        status, why = SUPPORTED, "the pooled result clears the registered ship rule and no effort level contradicts it"
    return status, why, nums


def evaluate(results_dir: Path, *, allow_simulated: bool = False) -> list[Finding]:
    """Findings for every condition a study registered a recommendation for."""
    study, _, rows, strict, source, where = _load(results_dir, allow_simulated)
    out = []
    for cond, rec in sorted(study.recommends.items()):
        status, why, nums = _classify(rows, cond, strict)
        out.append(Finding(condition=cond, rule_id=rec["rule_id"], kind=rec["kind"], name=rec["name"], reason=rec.get("reason", ""),
                           source=source, study_id=study.id, results_dir=where, status=status, why=why, **nums))
    return out


def evaluate_priors(results_dir: Path, *, allow_simulated: bool = False) -> list[PriorFinding]:
    """What every non-baseline condition of a study contributes to priors.toml, with the reason.

    A prior is written only for a condition that changes one optimizer and whose pooled result is SUPPORTED, the
    same bar a recommender rule must clear (internal/experiment checks it again with Prior.Supports).
    """
    study, versions, rows, strict, source, where = _load(results_dir, allow_simulated)
    agent = str(versions.get("agent") or study.agent)
    agent_version = str(versions.get("agent_version_pinned") or "")
    auth = str(versions.get("auth") or LAB_AUTH)
    if auth not in AUTHS:
        raise DefaultsError(f"{results_dir}: versions.json says auth = {auth!r}; it must be one of {', '.join(AUTHS)}.")
    out = []
    for cond, _ in study.comparisons:
        base = dict(condition=cond, source=source, results_dir=where, agent=agent, agent_version=agent_version, auth=auth)
        name, refused = single_item(cond, study.agent, study.route_to)
        if refused:
            out.append(PriorFinding(**base, name="", written=False, why=refused))
            continue
        status, why, nums = _classify(rows, cond, strict)
        if status != SUPPORTED:
            out.append(PriorFinding(**base, name=name, written=False, why=why, **nums))
        elif not agent_version:
            out.append(PriorFinding(**base, name=name, written=False,
                                    why="versions.json does not record the pinned agent version", **nums))
        else:
            out.append(PriorFinding(**base, name=name, written=True, why=why, **nums))
    return out


# --- TOML output ------------------------------------------------------------

def _v(x) -> str:
    if isinstance(x, bool):
        return "true" if x else "false"
    if isinstance(x, int):
        return str(x)
    if isinstance(x, float):
        return repr(round(x, 6))
    if isinstance(x, str):
        return json.dumps(x)
    if isinstance(x, list):
        return "[" + ", ".join(_v(i) for i in x) + "]"
    raise DefaultsError(f"cannot write {x!r} to TOML")


def _rule_text(r: dict) -> str:
    lines = ["[[rule]]"]
    for k in ("id", "kind", "name", "action", "evidence", "source", "reason"):
        if r.get(k) not in (None, ""):
            lines.append(f"{k} = {_v(r[k])}")
    if r.get("when"):
        lines.append("[rule.when]")
        lines += [f"{k} = {_v(v)}" for k, v in r["when"].items()]
    return "\n".join(lines)


def generate(seed_text: str, result_dirs: list[Path], *, allow_simulated: bool = False) -> tuple[str, str, list[Finding]]:
    """Returns (defaults.toml text, priors.toml text, every finding)."""
    defaults, priors, findings, _ = generate_all(seed_text, result_dirs, allow_simulated=allow_simulated)
    return defaults, priors, findings


def generate_all(seed_text: str, result_dirs: list[Path], *, allow_simulated: bool = False
                 ) -> tuple[str, str, list[Finding], list[PriorFinding]]:
    """Returns (defaults.toml text, priors.toml text, every rule finding, every prior finding)."""
    seed = tomllib.loads(seed_text)
    if seed.get("version") != 1:
        raise DefaultsError("the seed file must be schema version 1.")
    dirs = sorted(result_dirs, key=lambda p: str(p.resolve()))
    findings = [f for d in dirs for f in evaluate(d, allow_simulated=allow_simulated)]
    prior_findings = [f for d in dirs for f in evaluate_priors(d, allow_simulated=allow_simulated)]
    rules = [dict(r) for r in seed.get("rule", [])]
    for r in rules:
        if r.get("evidence") != "none":
            raise DefaultsError(f"seed rule {r.get('id')!r} is not evidence = \"none\"; the seed holds only rules of thumb.")
    # per recommended (kind, name): the strongest supported finding wins; any contradiction removes the rule
    best: dict[tuple[str, str], Finding] = {}
    dropped: set[tuple[str, str]] = set()
    for f in findings:
        key = (f.kind, f.name)
        if f.status == CONTRADICTED:
            dropped.add(key)
        elif f.status == SUPPORTED and (key not in best or f.pairs > best[key].pairs):
            best[key] = f
    out_rules: list[dict] = []
    for r in rules:
        key = (r["kind"], r["name"])
        if key in dropped:
            continue
        if key in best:
            r = {**r, "evidence": "benchmark", "source": best[key].source}
        out_rules.append(r)
    have = {(r["kind"], r["name"]) for r in out_rules}
    for key, f in sorted(best.items(), key=lambda kv: kv[1].rule_id):
        if key in have or key in dropped or f.kind == "prior":
            continue    # a "prior" finding feeds priors.toml only; it never becomes a recommender rule
        if not f.reason.strip():
            raise DefaultsError(f"{f.study_id} found support for {f.name} but registered no `reason` template and the seed has no rule for it.")
        out_rules.append({"id": f.rule_id, "kind": f.kind, "name": f.name, "action": "shadow" if f.kind == "optimizer" else "use_profile",
                          "evidence": "benchmark", "source": f.source, "reason": f.reason, "when": {}})
    ids = [r["id"] for r in out_rules]
    if len(set(ids)) != len(ids):
        raise DefaultsError("two generated rules share an id; rename one in the study's `recommends`.")

    used = sorted({f.results_dir for f in best.values()})
    release = seed.get("release", "seed") if not best else "bench-" + _release_stamp(used)
    head = [
        "# GENERATED by `python -m trovebench defaults`. Do not edit by hand.",
        "# Inputs: bench/defaults_seed.toml (rules of thumb, evidence = \"none\") plus these pre-registered result folders:",
        *(f"#   {d}" for d in (used or ["(none: no result met the ship rule, so every rule is still a rule of thumb)"])),
        "# A rule is evidence = \"benchmark\" only when a study's pooled result cleared its registered ship rule and no effort level",
        "# contradicted it. Rules the results contradict are removed. See docs/benchmark-methodology.md and docs/recommend.md.",
        "# Rules only ever suggest the safe first step: an optimizer in shadow mode (estimate only, change nothing) or a settings profile.",
        "# Reasons are templates. Placeholders: {sessions} {files_read} {repeat_reads} {large_results} {dup_ratio} {error_share}",
        "# {compactions} {size} {framework} {task}. They are filled with numbers and fixed names only.",
        "version = 1",
        f"release = {_v(release)}",
        f"min_sessions = {int(seed.get('min_sessions', 3))}",
    ]
    defaults_text = "\n".join(head) + "\n\n" + "\n\n".join(_rule_text(r) for r in out_rules) + "\n"

    pri = ["# GENERATED by `python -m trovebench defaults`. Do not edit by hand. Version 1.",
           "# Each table is one optimizer's result from a pre-registered, real benchmark study that changed that optimizer alone,",
           "# as fractions (-0.08 = 8% cheaper). Bundles (trove_full, passthrough_plugin, hooks, ...) never become a prior.",
           "# auth says how the study's agent was signed in; an api_key prior is widened when it seeds a subscriber's belief.",
           "version = 1"]
    best_prior: dict[str, PriorFinding] = {}
    for f in prior_findings:      # per optimizer, the study with the most pairs wins
        if f.written and (f.name not in best_prior or f.pairs > best_prior[f.name].pairs):
            best_prior[f.name] = f
    for name, f in sorted(best_prior.items()):
        pri += ["", f"[optimizers.{name}]", f"cost_change = {_v(f.cost_change)}", f"cost_ci_low = {_v(f.cost_ci[0])}",
                f"cost_ci_high = {_v(f.cost_ci[1])}", f"success_diff = {_v(f.success_diff)}", f"success_ci_low = {_v(f.success_ci_low)}",
                f"pairs = {f.pairs}", f"source = {_v(f.source)}", f"agent = {_v(f.agent)}", f"agent_version = {_v(f.agent_version)}",
                f"auth = {_v(f.auth)}"]
    return defaults_text, "\n".join(pri) + "\n", findings, prior_findings


def _release_stamp(dirs: list[str]) -> str:
    stamps = [m.group(0) for d in dirs if (m := re.search(r"\d{4}-\d{2}-\d{2}", d))]
    return max(stamps) if stamps else "-".join(dirs)
