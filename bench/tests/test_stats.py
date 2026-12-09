import pytest
from helpers import paired_runs, rec

from trovebench.stats import (
    DONT_SHIP, NEED_MORE_DATA, SHIP, ShipRule, bootstrap_ci, compare, make_pairs, summarize,
)

RULE = ShipRule(bootstrap_resamples=2000)


def verdict(records, rule=RULE):
    pairs = make_pairs(records, rule.reference, "all_safe")
    return compare(pairs, "all_safe", rule)


@pytest.mark.parametrize(
    "name, runs, want",
    [
        ("clear saving, no quality loss", paired_runs(40, 1.0, 0.8), SHIP),
        ("saving but too few pairs", paired_runs(10, 1.0, 0.8), NEED_MORE_DATA),
        ("no saving at all", paired_runs(40, 1.0, 1.0), DONT_SHIP),
        ("saving but success collapses", paired_runs(40, 1.0, 0.8, tr_pass=lambda i: False), DONT_SHIP),
        ("costs more", paired_runs(40, 1.0, 1.3), DONT_SHIP),
        ("noisy saving straddles threshold",
         paired_runs(40, 1.0, lambda i: 0.5 if (i // 2) % 2 else 1.2), NEED_MORE_DATA),   # noise between tasks
    ],
)
def test_ship_rule_table(name, runs, want):
    assert verdict(runs).verdict == want, name


def test_ship_requires_both_conditions():
    # 20% cheaper, but the success drop is 10 points (4 of 40 pairs flip), beyond the 5-point margin.
    runs = paired_runs(40, 1.0, 0.8, tr_pass=lambda i: i % 10 != 0)
    c = verdict(runs)
    assert c.success_diff_pts == pytest.approx(-10.0)
    assert c.verdict != SHIP


def test_t3_ship_rule_uses_a_stricter_test_fail_margin():
    assert ShipRule.from_dict({"tier": "T3", "success_margin_pts": 5}).success_margin_pts == 2.0
    assert ShipRule.from_dict({"tier": "T2", "success_margin_pts": 5}).success_margin_pts == 5.0
    assert ShipRule.from_dict({"tier": "T3", "success_margin_pts": 1}).success_margin_pts == 1.0  # already stricter
    with pytest.raises(ValueError):
        ShipRule.from_dict({"tier": "T9"})
    # 200 pairs, 20% cheaper, tests fail in 4 more treated runs (2 points): fine for T2, not proven safe for T3.
    runs = paired_runs(200, 1.0, 0.8, tr_pass=lambda i: i % 50 != 0)
    t2 = verdict(runs, ShipRule(bootstrap_resamples=2000, tier="T2"))
    t3 = verdict(runs, ShipRule(bootstrap_resamples=2000, tier="T3"))
    assert t2.verdict == SHIP, t2.reason
    assert t3.verdict != SHIP, t3.reason
    assert "test_fail_rate" in t3.reason


def test_cost_change_estimate():
    c = verdict(paired_runs(40, 1.0, 0.8))
    assert c.cost_change_pct == pytest.approx(-20.0)
    assert c.n_pairs == 40


def test_deterministic():
    runs = paired_runs(40, 1.0, lambda i: 0.5 if i % 2 else 1.2)
    assert verdict(runs) == verdict(runs)


def test_pairing_drops_unmatched_and_excluded():
    runs = paired_runs(6, 1.0, 0.8)
    runs.append(rec("lonely", 0, "all_safe", 0.5))                      # no reference partner
    runs.append(rec("task0", 5, "passthrough", 1.0, status="infra"))    # excluded
    runs.append(rec("task0", 5, "all_safe", 0.5))                       # partner excluded
    runs.append(rec("task1", 7, "passthrough", None))                   # unknown cost
    runs.append(rec("task1", 7, "all_safe", 0.5))
    assert len(make_pairs(runs, "passthrough", "all_safe")) == 6


def test_no_pairs_is_need_more_data():
    assert compare([], "all_safe", RULE).verdict == NEED_MORE_DATA


def test_zero_reference_cost_is_an_error():
    with pytest.raises(ValueError, match="zero total cost"):
        verdict(paired_runs(4, 0.0, 0.0))


def test_bootstrap_constant_and_bounds():
    vals = [3.0] * 10
    lo, hi = bootstrap_ci(10, lambda idx: sum(vals[i] for i in idx) / len(idx),
                          resamples=500, seed=1, confidence=0.95)
    assert lo == hi == 3.0
    with pytest.raises(ValueError):
        bootstrap_ci(0, lambda idx: 0.0, resamples=10, seed=1, confidence=0.9)


def test_summarize():
    runs = paired_runs(10, 1.0, 0.5, tr_pass=lambda i: i < 5) + [rec("x", 0, "all_safe", None, status="infra")]
    s = summarize(runs, "all_safe", RULE)
    assert s.n_runs == 10 and s.n_excluded == 1
    assert s.mean_cost == pytest.approx(0.5) and s.median_cost == pytest.approx(0.5)
    assert s.success_rate == pytest.approx(0.5)
    assert s.success_ci[0] < 0.5 < s.success_ci[1]


def test_summarize_empty():
    assert summarize([], "direct", RULE).n_runs == 0


@pytest.mark.parametrize(
    "bad", [{"confidence": 1.2}, {"bootstrap_resamples": 5}, {"min_pairs": 1}, {"min_cost_reduction_pct": -1}]
)
def test_rule_validation(bad):
    with pytest.raises(ValueError):
        ShipRule.from_dict(bad)


def test_interval_resamples_whole_tasks_not_runs():
    # 40 tasks, 5 repeats each. A task's cost change is the same across its repeats, so repeats add runs but no
    # independent information: the interval must match one run per task, not shrink with the run count.
    def runs(repeats):
        out = []
        for t in range(40):
            tr = 0.6 if t % 2 else 1.3          # half the tasks get cheaper, half dearer
            for s in range(repeats):
                out.append(rec(f"task{t:02d}", s, "passthrough", 1.0))
                out.append(rec(f"task{t:02d}", s, "all_safe", tr))
        return out

    one, five = verdict(runs(1)), verdict(runs(5))
    assert five.n_pairs == 200 and one.n_pairs == 40
    assert five.cost_ci == pytest.approx(one.cost_ci)
    assert five.verdict == one.verdict


# ---- cost per passing task (primary metric cost_per_pass_usd) ----------------------------------------------------

def test_per_pass_change_pct_edges():
    import math

    from trovebench.stats import per_pass_change_pct
    assert per_pass_change_pct(10, 10, 8, 10) == pytest.approx(-20.0)
    assert per_pass_change_pct(10, 10, 8, 5) == pytest.approx(60.0)     # cheaper in total, dearer per pass
    assert math.isnan(per_pass_change_pct(10, 0, 8, 5))                 # no reference pass: undefined
    assert per_pass_change_pct(10, 5, 8, 0) == math.inf                 # treated never passes


def test_per_pass_rule_does_not_count_giving_up_as_a_saving():
    per_pass = ShipRule(bootstrap_resamples=2000, cost_metric="per_pass")
    # 20% cheaper and as good: a saving either way.
    assert verdict(paired_runs(40, 1.0, 0.8), per_pass).verdict == SHIP
    # 10% cheaper in total but passes only half the tasks against all of them: per pass it costs 80% more.
    runs = paired_runs(40, 1.0, 0.9, tr_pass=lambda i: (i // 2) % 2 == 0)
    total, pp = verdict(runs), verdict(runs, per_pass)
    assert total.cost_change_pct == pytest.approx(-10.0)
    assert pp.cost_change_pct == pytest.approx(80.0) and pp.verdict == DONT_SHIP
    assert pp.reason.startswith("Even the best case")
    with pytest.raises(ValueError, match="cost_metric"):
        ShipRule.from_dict({"cost_metric": "median"})


def test_per_pass_rule_needs_reference_passes():
    rule = ShipRule(bootstrap_resamples=2000, cost_metric="per_pass")
    # The reference passes in only 2 of 40 runs, so most resamples have no reference pass.
    c = verdict(paired_runs(40, 1.0, 0.8, ref_pass=lambda i: i == 0), rule)
    assert c.verdict == NEED_MORE_DATA and "undefined" in c.reason
