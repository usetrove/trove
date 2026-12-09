import base64
import json
import subprocess

import pytest

from trovebench.manifest import load_tasks, parse_task
from trovebench.sources import mine, polyglot, swebench
from trovebench.sources.common import apply_patch_step, is_test_path, split_diff

DIFF = (
    "diff --git a/src/app.py b/src/app.py\n--- a/src/app.py\n+++ b/src/app.py\n@@ -1 +1 @@\n-x = 1\n+x = 2\n"
    "diff --git a/tests/test_app.py b/tests/test_app.py\n--- a/tests/test_app.py\n+++ b/tests/test_app.py\n@@ -1 +1 @@\n-a\n+b\n"
)


def test_split_diff_and_test_paths():
    parts = split_diff(DIFF)
    assert [p for p, _ in parts] == ["src/app.py", "tests/test_app.py"]
    assert "".join(c for _, c in parts) == DIFF
    for p in ("tests/a.py", "pkg/test_x.py", "x_test.go", "web/a.test.ts", "src/__tests__/a.js", "spec/a.rb"):
        assert is_test_path(p), p
    for p in ("src/app.py", "latest/readme.md", "contest.py", "src/attestation.py"):
        assert not is_test_path(p), p


def test_apply_patch_step_roundtrips_and_limits():
    step = apply_patch_step("it's a 'quoted' EOF\n")
    b64 = step.split()[1]
    assert base64.b64decode(b64).decode() == "it's a 'quoted' EOF\n"
    with pytest.raises(ValueError, match="limit"):
        apply_patch_step("x" * 200_000)


# --- polyglot -------------------------------------------------------------------

def fake_checkout(root):
    for name in ("alpha", "beta", "gamma"):
        ex = root / "python" / "exercises" / "practice" / name
        (ex / ".docs").mkdir(parents=True)
        (ex / ".meta").mkdir()
        (ex / ".docs" / "instructions.md").write_text(f"Do the {name} thing.\n")
        (ex / ".meta" / "config.json").write_text(json.dumps({"files": {"solution": [f"{name}.py"], "test": [f"{name}_test.py"]}}))
    (root / "python" / "exercises" / "practice" / "alpha" / ".docs" / "instructions.append.md").write_text("Extra note.\n")


def test_polyglot_generate(tmp_path):
    co, out = tmp_path / "co", tmp_path / "out"
    fake_checkout(co)
    tasks = polyglot.generate(co, "a" * 40, out, n=2, seed=1)
    assert len(tasks) == 2
    loaded = load_tasks(out)
    assert [t.id for t in loaded] == sorted(t.id for t in tasks)
    t = next(t for t in loaded if t.id.endswith("alpha")) if any(t.id.endswith("alpha") for t in loaded) else loaded[0]
    assert "Do not modify the tests" in t.prompt
    assert any(".meta" in s and "rm -rf" in s for s in t.setup)           # reference solutions are removed
    assert t.grading_setup[0].startswith("git checkout " + "a" * 40)       # tests restored before grading
    assert t.dataset_commit == "a" * 40 and "Exercism" in t.attribution
    # deterministic for a seed
    again = polyglot.generate(co, "a" * 40, tmp_path / "out2", n=2, seed=1)
    assert [x.id for x in again] == [x.id for x in tasks]


def test_polyglot_empty_checkout(tmp_path):
    (tmp_path / "python" / "exercises" / "practice").mkdir(parents=True)
    with pytest.raises(ValueError, match="No Python exercises"):
        polyglot.generate(tmp_path, "c", tmp_path / "o", n=1, seed=1)


# --- swebench -------------------------------------------------------------------

def swe_row(i, repo="psf/requests"):
    return {"repo": repo, "instance_id": f"{repo.replace('/', '__')}-{i}", "base_commit": f"{i:040d}", "patch": "gold\n",
            "test_patch": DIFF, "problem_statement": f"problem {i}", "difficulty": "<15 min fix",
            "created_at": "2022-03-03T15:14:54Z", "FAIL_TO_PASS": '["tests/test_app.py::test_a[x y]"]'}


def fake_get(rows, shas):
    calls = {"sha": 0}

    def get(url):
        if url == swebench.HF_API:
            s = shas[min(calls["sha"], len(shas) - 1)]
            calls["sha"] += 1
            return {"sha": s}
        off = int(url.split("offset=")[1].split("&")[0])
        return {"rows": [{"row": r} for r in rows[off:off + 100]], "num_rows_total": len(rows)}

    return get


def test_swebench_fetch_pages_and_revision_check():
    rows = [swe_row(i) for i in range(230)]
    got, rev = swebench.fetch_rows(fake_get(rows, ["abc", "abc"]))
    assert len(got) == 230 and rev == "abc"
    with pytest.raises(RuntimeError, match="changed while downloading"):
        swebench.fetch_rows(fake_get(rows, ["abc", "def"]))


def test_swebench_generate_filters_runners(tmp_path):
    rows = [swe_row(i) for i in range(5)] + [swe_row(9, "django/django"), swe_row(8, "sympy/sympy")]
    tasks = swebench.generate(rows, "rev123", tmp_path, n=50, seed=1)
    assert len(tasks) == 5 and all("django" not in t.id and "sympy" not in t.id for t in tasks)
    t = load_tasks(tmp_path)[0]
    assert t.dataset_commit == "rev123" and t.success_cmd.endswith("'tests/test_app.py::test_a[x y]'")
    assert (tmp_path / t.id / "gold.patch").read_text() == "gold\n"
    assert t.id == t.id.lower() and t.source == "swebench"


def test_swebench_environment_is_dated_to_the_pull_request(tmp_path):
    t = swebench.generate([swe_row(1)], "rev", tmp_path, n=1, seed=1, image="python:3.9-slim")[0]
    install = t.setup[-1]
    # a 2022 task keeps its own date for dependencies but never gets a setuptools older than the floor
    assert "--exclude-newer 2022-03-03 --exclude-newer-package setuptools=2023-01-15 -e . pytest" in install
    assert "|| " in install and "--exclude-newer 2023-01-15 -e . pytest" in install   # fallback: whole cutoff at the floor
    assert any("locale-gen" in s for s in t.setup)


def test_swebench_newer_tasks_keep_their_own_date():
    s = swebench.install_step("2024-05-01")
    assert "--exclude-newer 2024-05-01 --exclude-newer-package setuptools=2024-05-01" in s
    assert "--exclude-newer 2024-05-01 -e . pytest" in s.split("||")[1]


def test_swebench_grading_falls_back_to_whole_files():
    files = ["tests/test_app.py"]
    base = swe_row(1)
    for bad in (None, "", "[]", "not json"):
        assert swebench.success_cmd({**base, "FAIL_TO_PASS": bad}, files).endswith("tests/test_app.py")
    huge = '["' + "a" * (swebench.MAX_TEST_ARGS + 1) + '"]'
    assert swebench.success_cmd({**base, "FAIL_TO_PASS": huge}, files).endswith("tests/test_app.py")


def test_swebench_row_without_a_date_is_skipped(tmp_path):
    row = {k: v for k, v in swe_row(1).items() if k != "created_at"}
    assert swebench.generate([row], "rev", tmp_path, n=1, seed=1, image="python:3.9-slim") == []


def test_swebench_official_image_name():
    # the pattern seen in a real harness run (2026-11-14)
    assert (swebench.official_image("matplotlib__matplotlib-25960")
            == "swebench/sweb.eval.x86_64.matplotlib_1776_matplotlib-25960:latest")
    assert swebench.official_image("pylint-dev__pylint-7080", "arm64").startswith("swebench/sweb.eval.arm64.pylint-dev_1776_")


def test_swebench_defaults_to_the_official_prebuilt_image(tmp_path):
    t = load_tasks(_gen(tmp_path))[0]
    assert t.image == swebench.official_image("psf__requests-1")
    assert t.repo_path == "/testbed" and t.setup == ()     # nothing to clone or install
    assert t.grading_setup and t.success_cmd.startswith("python -m pytest")


def _gen(tmp_path):
    swebench.generate([swe_row(1)], "rev", tmp_path, n=1, seed=1)
    return tmp_path


def test_prebuilt_dockerfile_links_the_repo_and_skips_clone_and_setup(tmp_path):
    from trovebench import docker_env as de
    from trovebench.agent.fake import FakeAgent

    t = load_tasks(_gen(tmp_path))[0]
    text = de.render_dockerfile(t, FakeAgent(), None)
    assert text.startswith(f"FROM {t.image}\n")
    assert "RUN ln -s /testbed /work" in text and "WORKDIR /work" in text
    assert "git remote add" not in text and "bash\", \"-lc" not in text


def test_prebuilt_repo_path_must_be_a_plain_absolute_path():
    import dataclasses

    from trovebench import docker_env as de
    from trovebench.agent.fake import FakeAgent

    t = parse_task(dict(id="t", source="swebench", repo="r", base_commit="c", license="MIT", prompt="p",
                        image="i", success_cmd="true", timeout_s=60, repo_path="/testbed"))
    assert "RUN ln -s /testbed /work" in de.render_dockerfile(t, FakeAgent(), None)
    for bad in ("testbed", "/x; rm -rf /", "/a b"):
        with pytest.raises(de.DockerError):
            de.render_dockerfile(dataclasses.replace(t, repo_path=bad), FakeAgent(), None)


# --- miner ----------------------------------------------------------------------

REPO = mine.RepoSpec("o/r", "python:3.12-slim", ("pip install -e .",), "python -m pytest -q {test_files}")


def mining_get(license="MIT", body="Fixes #7", diff=DIFF):
    pr = {"number": 12, "merged_at": "2026-10-20T10:00:00Z", "body": body, "title": "fix it", "merge_commit_sha": "m" * 40}
    old = {"number": 3, "merged_at": "2026-01-01T00:00:00Z", "body": "Fixes #1", "title": "old", "merge_commit_sha": "o" * 40}
    unmerged = {"number": 4, "merged_at": None, "body": "Fixes #2", "title": "x", "merge_commit_sha": None}

    def get(url, accept):
        if url.endswith("/repos/o/r"):
            return {"license": {"spdx_id": license}}
        if "/pulls?" in url:
            return [pr, old, unmerged] if "page=1" in url else []
        if url.endswith("/pulls/12"):
            return diff
        if "/commits/" in url:
            return {"parents": [{"sha": "b" * 40}]}
        if url.endswith("/issues/7"):
            return {"title": "Crash on start", "body": "Steps...", "html_url": "https://github.com/o/r/issues/7"}
        raise AssertionError(url)

    return get


def test_mine_accepts_recent_pr_with_tests(tmp_path):
    tasks, skips = mine.mine_repo(REPO, mining_get(), "2026-10-01", tmp_path, limit=5)
    assert len(tasks) == 1 and skips == []
    t = tasks[0]
    assert t.base_commit == "b" * 40 and t.license == "MIT" and "Crash on start" in t.prompt
    assert t.success_cmd == "python -m pytest -q tests/test_app.py"
    assert t.issue_url.endswith("/issues/7") and "merged:2026-10-20" in t.tags
    gold = (tmp_path / t.id / "gold.patch").read_text()
    assert "src/app.py" in gold and "tests/test_app.py" not in gold            # fix and tests are kept apart


def test_mine_rejects_bad_candidates(tmp_path):
    t, s = mine.mine_repo(REPO, mining_get(license="GPL-3.0"), "2026-10-01", tmp_path, limit=5)
    assert t == [] and "license GPL-3.0" in s[0]
    t, s = mine.mine_repo(REPO, mining_get(body="no reference"), "2026-10-01", tmp_path, limit=5)
    assert t == [] and "no 'fixes #N'" in s[0]
    only_src = DIFF.split("diff --git a/tests")[0]
    t, s = mine.mine_repo(REPO, mining_get(diff=only_src), "2026-10-01", tmp_path, limit=5)
    assert t == [] and "source and test" in s[0]


def test_load_repos_validation(tmp_path):
    p = tmp_path / "r.yaml"
    p.write_text("repos:\n  - repo: a/b\n    image: i\n    test_cmd: pytest\n")
    with pytest.raises(ValueError, match="test_files"):
        mine.load_repos(p)
    p.write_text("repos: []\n")
    with pytest.raises(ValueError, match="no repos"):
        mine.load_repos(p)
    p.write_text("repos:\n  - repo: a/b\n    image: i\n    test_cmd: 'pytest {test_files}'\n")
    assert mine.load_repos(p)[0].repo == "a/b"


def test_gold_and_test_patches_apply_to_a_real_repo(tmp_path):
    """The split diff must really apply with git, not just look right."""
    r = tmp_path / "repo"
    (r / "src").mkdir(parents=True)
    (r / "tests").mkdir()
    (r / "src" / "app.py").write_text("x = 1\n")
    (r / "tests" / "test_app.py").write_text("a\n")
    run = lambda *a, **k: subprocess.run(a, cwd=r, check=True, capture_output=True, text=True, **k)
    run("git", "init", "-q")
    run("git", "add", "-A")
    run("git", "-c", "user.name=t", "-c", "user.email=t@t", "commit", "-qm", "base")
    parts = dict(split_diff(DIFF))
    for chunk in parts.values():
        run("git", "apply", "--whitespace=nowarn", "-", input=chunk)
    assert (r / "src" / "app.py").read_text() == "x = 2\n" and (r / "tests" / "test_app.py").read_text() == "b\n"


def test_swebench_min_files_keeps_fixes_that_touch_many_source_files(tmp_path):
    def patch(*paths):
        return "".join(f"diff --git a/{q} b/{q}\n--- a/{q}\n+++ b/{q}\n@@ -1 +1 @@\n-a\n+b\n" for q in paths)
    wide = {**swe_row(1), "patch": patch("src/a.py", "src/b.py", "src/c.py", "tests/test_a.py")}
    narrow = {**swe_row(2), "patch": patch("src/a.py", "src/b.py", "tests/test_a.py", "tests/test_b.py")}
    assert swebench.source_files_changed(wide) == 3 and swebench.source_files_changed(narrow) == 2
    got = swebench.generate([wide, narrow], "rev", tmp_path / "a", n=10, seed=1, min_files=3)
    assert [t.id for t in got] == ["swebench-psf__requests-1"]
    assert len(swebench.generate([wide, narrow], "rev", tmp_path / "b", n=10, seed=1)) == 2   # default filters nothing
    with pytest.raises(ValueError, match="3\\+ source files"):
        swebench.generate([narrow], "rev", tmp_path / "c", n=10, seed=1, min_files=3)
