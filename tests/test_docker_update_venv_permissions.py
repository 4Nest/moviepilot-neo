"""
验证 docker/update.sh 依赖同步后归一 /opt/venv 权限及脚本安全性（#7756）：
- bash -n 语法检查零报错
- normalize_venv_permissions 仅放宽 venv 内部目录/文件权限（a+rX），不触碰外部文件且幂等
- 拒绝 .. 路径、危险系统根路径及非 venv 目录
- 端到端依赖更新：子进程使用 UMASK、安装成功后自动归一权限、安装失败不触碰 venv 且不覆盖 /app
"""

from __future__ import annotations

import os
import stat
import subprocess
import textwrap
import zipfile
from pathlib import Path

import pytest


REPO_ROOT = Path(__file__).resolve().parents[1]
UPDATE_SCRIPT = REPO_ROOT / "docker" / "update.sh"


def _make_executable(path: Path, content: str) -> None:
    path.write_text(content, encoding="utf-8")
    path.chmod(path.stat().st_mode | stat.S_IXUSR | stat.S_IXGRP | stat.S_IXOTH)


def _create_backend_zip(zip_path: Path, req_in: str) -> None:
    with zipfile.ZipFile(zip_path, "w") as zf:
        zf.writestr("moviepilot-neo-beta/app/main.py", "print('neo-main')\n")
        zf.writestr("moviepilot-neo-beta/app/plugins/__init__.py", "# init\n")
        zf.writestr(
            "moviepilot-neo-beta/version.py",
            "APP_VERSION = 'v2.16.20'\nFRONTEND_VERSION = 'v2.16.20'\n",
        )
        zf.writestr("moviepilot-neo-beta/requirements.in", req_in)
        zf.writestr("moviepilot-neo-beta/requirements.txt", "-r requirements.in\n")


def _create_frontend_zip(zip_path: Path) -> None:
    with zipfile.ZipFile(zip_path, "w") as zf:
        zf.writestr("dist/index.html", "<html><body>v2.16.20</body></html>\n")


def test_update_sh_bash_syntax_is_valid() -> None:
    """docker/update.sh 必须通过 bash -n 语法检查且零报错。"""
    res = subprocess.run(
        ["bash", "-n", str(UPDATE_SCRIPT)],
        capture_output=True,
        text=True,
        check=False,
    )
    assert res.returncode == 0, res.stderr


def test_normalize_venv_permissions_relaxes_only_inside_venv_and_is_idempotent(
    tmp_path: Path,
) -> None:
    """root 同步留下的 0700/0600 目录与文件必须归一为非 root 可读，不收紧既有权限且不触碰外部文件。"""
    venv = tmp_path / "venv"
    site_packages = venv / "lib" / "python3.12" / "site-packages"
    pkg_dir = site_packages / "brotli_pkg"
    (venv / "bin").mkdir(parents=True)
    pkg_dir.mkdir(parents=True)

    python3_bin = venv / "bin" / "python3"
    python3_bin.write_text("#!/bin/bash\n", encoding="utf-8")
    python3_bin.chmod(0o755)

    kept = site_packages / "kept.py"
    kept.write_text("kept = True\n", encoding="utf-8")
    kept.chmod(0o644)

    restricted_exec = site_packages / "brotli.py"
    restricted_exec.write_text("x = 1\n", encoding="utf-8")
    restricted_exec.chmod(0o700)

    restricted_mod = pkg_dir / "__init__.py"
    restricted_mod.write_text("y = 2\n", encoding="utf-8")
    restricted_mod.chmod(0o600)

    pkg_dir.chmod(0o700)
    venv.chmod(0o700)

    outside = tmp_path / "outside.py"
    outside.write_text("secret = 1\n", encoding="utf-8")
    outside.chmod(0o600)

    script = textwrap.dedent(
        f"""\
        set -euo pipefail
        VENV_PATH="$1"
        MP_UPDATE_SOURCE_ONLY=true source "{UPDATE_SCRIPT}"
        normalize_venv_permissions
        normalize_venv_permissions
        """
    )
    res = subprocess.run(
        ["bash", "-c", script, "normalize-test", str(venv)],
        capture_output=True,
        text=True,
        check=False,
    )
    assert res.returncode == 0, res.stdout + res.stderr

    assert venv.stat().st_mode & 0o777 == 0o755
    assert pkg_dir.stat().st_mode & 0o777 == 0o755
    assert restricted_exec.stat().st_mode & 0o777 == 0o755
    assert restricted_mod.stat().st_mode & 0o777 == 0o644
    assert kept.stat().st_mode & 0o777 == 0o644
    assert outside.stat().st_mode & 0o777 == 0o600
    assert restricted_exec.stat().st_mode & stat.S_IROTH
    assert restricted_mod.stat().st_mode & stat.S_IROTH


@pytest.mark.parametrize(
    "bad_kind",
    ["dotdot", "no_python", "empty", "system_root"],
)
def test_normalize_venv_permissions_rejects_unsafe_or_non_venv_paths(
    tmp_path: Path,
    bad_kind: str,
) -> None:
    """包含 ..、缺少 python 可执行文件、空路径或系统根路径时必须安全跳过，不改动文件权限。"""
    target_dir = tmp_path / "target"
    target_dir.mkdir()
    secret = target_dir / "secret.py"
    secret.write_text("x = 1\n", encoding="utf-8")
    secret.chmod(0o600)

    if bad_kind == "dotdot":
        (target_dir / "bin").mkdir()
        (target_dir / "bin" / "python3").write_text("#!/bin/bash\n", encoding="utf-8")
        venv_arg = str(target_dir / "sub" / "..")
    elif bad_kind == "no_python":
        venv_arg = str(target_dir)
    elif bad_kind == "empty":
        venv_arg = ""
    else:
        venv_arg = "/opt"

    script = textwrap.dedent(
        f"""\
        set -euo pipefail
        VENV_PATH="$1"
        MP_UPDATE_SOURCE_ONLY=true source "{UPDATE_SCRIPT}"
        normalize_venv_permissions
        """
    )
    res = subprocess.run(
        ["bash", "-c", script, "reject-test", venv_arg],
        capture_output=True,
        text=True,
        check=False,
    )
    assert res.returncode == 0, res.stdout + res.stderr
    assert secret.stat().st_mode & 0o777 == 0o600


def test_update_sh_normalizes_venv_permissions_after_pip_install_and_skips_on_failure(
    tmp_path: Path,
) -> None:
    """端到端依赖更新成功后应归一新装包权限且不改变调用方 umask；pip 安装失败时保留原环境不归一。"""
    app_dir = tmp_path / "app"
    public_dir = tmp_path / "public"
    config_dir = tmp_path / "config"
    venv_dir = tmp_path / "venv"
    venv_bin = venv_dir / "bin"
    site_packages = venv_dir / "lib" / "python3.12" / "site-packages"
    fixtures = tmp_path / "fixtures"

    (app_dir / "app" / "plugins").mkdir(parents=True)
    (app_dir / "app" / "helper").mkdir(parents=True)
    public_dir.mkdir(parents=True)
    config_dir.mkdir(parents=True)
    venv_bin.mkdir(parents=True)
    site_packages.mkdir(parents=True)
    fixtures.mkdir(parents=True)

    (app_dir / "app" / "main.py").write_text("print('old')\n", encoding="utf-8")
    (app_dir / "version.py").write_text("APP_VERSION = 'v2.16.19'\nFRONTEND_VERSION = 'v2.16.19'\n", encoding="utf-8")
    (app_dir / "requirements.in").write_text("fastapi==0.136.3\n", encoding="utf-8")
    (public_dir / "index.html").write_text("old\n", encoding="utf-8")

    real_python = REPO_ROOT / "venv" / "bin" / "python"
    (venv_bin / "python").symlink_to(real_python)
    (venv_bin / "python3").symlink_to(real_python)

    _create_backend_zip(fixtures / "backend-beta.zip", req_in="fastapi==0.136.4\nbrotli==1.1.0\n")
    _create_frontend_zip(fixtures / "dist.zip")

    _make_executable(
        venv_bin / "pip-compile",
        """#!/bin/bash
out=""
while [[ $# -gt 0 ]]; do
  case "$1" in
    -o) out="$2"; shift 2 ;;
    *) shift ;;
  esac
done
printf 'fastapi==0.136.4\\nbrotli==1.1.0\\n' > "$out"
""",
    )

    umask_log = tmp_path / "pip-umask.log"
    _make_executable(
        venv_bin / "pip",
        f"""#!/bin/bash
umask > "{umask_log}"
if [[ "${{FAKE_PIP_FAIL:-false}}" == "true" ]]; then
  mkdir -p "{site_packages}/broken_pkg"
  printf 'broken = 1\\n' > "{site_packages}/broken_pkg/__init__.py"
  chmod 0600 "{site_packages}/broken_pkg/__init__.py"
  exit 1
fi
mkdir -p "{site_packages}/brotli_pkg"
printf 'ok = 1\\n' > "{site_packages}/brotli.py"
chmod 0700 "{site_packages}/brotli.py"
printf 'ok = 2\\n' > "{site_packages}/brotli_pkg/__init__.py"
chmod 0600 "{site_packages}/brotli_pkg/__init__.py"
chmod 0700 "{site_packages}/brotli_pkg"
exit 0
""",
    )

    _make_executable(
        venv_bin / "curl",
        f"""#!/bin/bash
out=""
url=""
while [[ $# -gt 0 ]]; do
  case "$1" in
    -o) out="$2"; shift 2 ;;
    -x|-H|--connect-timeout|--max-time|--oauth2-bearer) shift 2 ;;
    -*) shift ;;
    *) url="$1"; shift ;;
  esac
done
if [[ "$url" == *"api.github.com/repos/4Nest/moviepilot-neo-frontend/releases"* ]]; then
  printf '[{{"tag_name":"v2.16.20","draft":false,"prerelease":false}}]'
  exit 0
elif [[ "$url" == *"archive/refs/heads/beta.zip"* ]]; then
  cp "{fixtures}/backend-beta.zip" "$out"
  exit 0
elif [[ "$url" == *"releases/download/v2.16.20/dist.zip"* ]]; then
  cp "{fixtures}/dist.zip" "$out"
  exit 0
elif [[ -n "$out" ]]; then
  printf 'ok' > "$out"
fi
exit 0
""",
    )

    base_env = os.environ.copy()
    base_env.update({
        "MOVIEPILOT_AUTO_UPDATE": "dev",
        "VENV_PATH": str(venv_dir),
        "CONFIG_DIR": str(config_dir),
        "MP_UPDATE_APP_ROOT": str(app_dir),
        "MP_UPDATE_PUBLIC_ROOT": str(public_dir),
        "MP_UPDATE_SYNC_SYSTEM_FILES": "false",
        "UMASK": "000",
    })

    # 1. pip 安装失败时：放弃更新，不覆盖原 /app，也不调用权限归一
    fail_env = {**base_env, "FAKE_PIP_FAIL": "true"}
    res_fail = subprocess.run(
        ["bash", str(UPDATE_SCRIPT)],
        env=fail_env,
        capture_output=True,
        text=True,
        check=False,
    )
    assert res_fail.returncode == 0, res_fail.stdout + res_fail.stderr
    assert "v2.16.19" in (app_dir / "version.py").read_text(encoding="utf-8")
    assert (site_packages / "broken_pkg" / "__init__.py").stat().st_mode & 0o777 == 0o600

    # 2. pip 安装成功时：以子进程 UMASK 运行，调用方 umask 保持不变，且 venv 新装包权限归一为可读
    caller_umask_log = tmp_path / "caller-umask.log"
    run_sourced = textwrap.dedent(
        f"""\
        umask 027
        source "{UPDATE_SCRIPT}"
        umask > "{caller_umask_log}"
        """
    )
    res_ok = subprocess.run(
        ["bash", "-c", run_sourced],
        env=base_env,
        capture_output=True,
        text=True,
        check=False,
    )
    assert res_ok.returncode == 0, res_ok.stdout + res_ok.stderr
    assert umask_log.read_text(encoding="utf-8").strip() == "0000"
    assert caller_umask_log.read_text(encoding="utf-8").strip() == "0027"
    assert "v2.16.20" in (app_dir / "version.py").read_text(encoding="utf-8")
    assert (site_packages / "brotli.py").stat().st_mode & 0o777 == 0o755
    assert (site_packages / "brotli_pkg").stat().st_mode & 0o777 == 0o755
    assert (site_packages / "brotli_pkg" / "__init__.py").stat().st_mode & 0o777 == 0o644
