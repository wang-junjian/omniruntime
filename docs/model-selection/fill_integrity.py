#!/usr/bin/env python3
"""用 ModelScope 公共 API 填充 OmniRuntime manifest 的 file_integrity。

背景：项目 manifest 要求每个声明文件都有真实的 size_bytes 与 SHA-256，
否则 manifest.LoadDir 会拒绝启动。手写或占位符都不行。

用法：
    python3 fill_integrity.py draft.json --repo unsloth/Qwen3.5-9B-GGUF --out filled.json

只依赖 Python 标准库。若某个声明文件在仓库中找不到，脚本以退出码 1 失败，
不会输出半成品。
"""

import argparse
import json
import sys
import urllib.error
import urllib.parse
import urllib.request

API = "https://modelscope.cn/api/v1/models/{repo}/repo/files?Revision={rev}&Recursive=true"
TIMEOUT = 30


def fetch_files(repo: str, rev: str) -> list:
    url = API.format(repo=urllib.parse.quote(repo, safe="/"), rev=urllib.parse.quote(rev, safe=""))
    try:
        with urllib.request.urlopen(url, timeout=TIMEOUT) as resp:
            payload = json.load(resp)
    except (urllib.error.URLError, TimeoutError) as exc:
        raise SystemExit(f"请求 ModelScope 失败：{exc}")
    if payload.get("Code") != 200:
        raise SystemExit(f"ModelScope 返回错误：{payload.get('Code')} {payload.get('Message', '')}")
    files = (payload.get("Data") or {}).get("Files") or []
    if not files:
        raise SystemExit("仓库文件列表为空")
    return files


def head_revision(files: list) -> str:
    """取最后一次提交的 commit，作为可复现的固定 revision。"""
    latest = max(files, key=lambda f: f.get("CommittedDate") or 0)
    rev = latest.get("Revision")
    if not rev:
        raise SystemExit("无法从文件列表推导仓库 commit")
    return rev


def main() -> int:
    ap = argparse.ArgumentParser()
    ap.add_argument("draft", help="草案 manifest")
    ap.add_argument("--repo", required=True, help="ModelScope 仓库，如 unsloth/Qwen3.5-9B-GGUF")
    ap.add_argument("--revision", default="master", help="拉取元数据时使用的分支或 commit，默认 master")
    ap.add_argument("--out", required=True, help="输出路径")
    args = ap.parse_args()

    with open(args.draft, encoding="utf-8") as fh:
        m = json.load(fh)

    files = fetch_files(args.repo, args.revision)
    by_path = {f["Path"]: f for f in files if f.get("Type") == "blob"}

    integrity = {}
    rows = []
    missing = []
    for path in m["files"]:
        entry = by_path.get(path)
        if entry is None:
            missing.append(path)
            continue
        sha = (entry.get("Sha256") or "").lower()
        size = int(entry.get("Size") or 0)
        if len(sha) != 64 or size <= 0:
            missing.append(path)
            continue
        integrity[path] = {"size_bytes": size, "sha256": sha}
        rows.append((path, size, sha))

    if missing:
        print("以下文件在仓库中不存在或缺少 SHA-256：", file=sys.stderr)
        for path in missing:
            print(f"  - {path}", file=sys.stderr)
        return 1

    m["file_integrity"] = integrity
    m["source"] = {"modelscope": args.repo, "revision": head_revision(files)}

    with open(args.out, "w", encoding="utf-8") as fh:
        json.dump(m, fh, ensure_ascii=False, indent=2)
        fh.write("\n")

    print(f"写入 {args.out}")
    print(f"revision {m['source']['revision']}")
    for path, size, sha in rows:
        print(f"  {path}\t{size}\t{sha}")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
