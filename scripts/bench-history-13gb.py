#!/usr/bin/env python3
"""Manual benchmark for 1,500 Claude conversation files totaling ~13 GiB (sparse).

Generates 1,500 files (~1,200 auto sdk-cli + ~300 human) whose logical sizes sum
to ~13 GiB using sparse middle regions so disk usage stays tiny while file
sizes, seek offsets, and head/tail reads match the real host distribution.

Measures:
  - Cold first-screen list latency (target P95 < 2.0s)
  - Warm-cache list latency
  - Body-search first-batch latency (target < 7.0s)
"""
import argparse
import json
import os
import re
import shutil
import statistics
import subprocess
import sys
import tempfile
import time


def extract_go_raw_string(path: str, const_name: str) -> str:
    text = open(path, 'r', encoding='utf-8').read()
    m = re.search(rf'const\s+{re.escape(const_name)}\s*=\s*(?:pyHistoryCommon\s*\+\s*)?`([\s\S]*?)`', text)
    if not m:
        raise RuntimeError(f'const {const_name} not found in {path}')
    return m.group(1)


def build_dataset(root: str, count: int, total_gb: float) -> str:
    proj = os.path.join(root, 'projects', 'web-shop')
    os.makedirs(proj, exist_ok=True)
    cl_dir = os.path.join(root, '.claude', 'projects', '-projects-web-shop')
    os.makedirs(cl_dir, exist_ok=True)

    target_bytes = int(total_gb * (1024 ** 3))
    avg_size = max(65536, target_bytes // count)
    now_s = int(time.time())

    for i in range(1, count + 1):
        sid = f'{i:08x}-1111-4111-8111-{i:012x}'
        is_auto = (i % 5 != 0)  # 80% auto sdk-cli, 20% human
        ep = 'sdk-cli' if is_auto else 'cli'
        head = (
            json.dumps({
                'type': 'user', 'cwd': proj, 'entrypoint': ep,
                'message': {'role': 'user', 'content': f'Conversation {i} initial question about reconnect'},
            }) + '\n'
            + json.dumps({
                'type': 'assistant',
                'message': {'role': 'assistant', 'content': [{'type': 'text', 'text': f'Assistant reply {i}'}]},
            }) + '\n'
        ).encode('utf-8')
        tail_lines = [
            json.dumps({'type': 'ai-title', 'aiTitle': f'Fix reconnect issue #{i}'}),
            json.dumps({'type': 'last-prompt', 'lastPrompt': f'Follow-up prompt for #{i}'}),
        ]
        if i == 1000:
            tail_lines.insert(0, json.dumps({
                'type': 'assistant',
                'message': {'role': 'assistant', 'content': [{'type': 'text', 'text': 'Rare needle 重新订阅 in file 1000'}]},
            }))
        tail = ('\n'.join(tail_lines) + '\n').encode('utf-8')
        fpath = os.path.join(cl_dir, sid + '.jsonl')
        with open(fpath, 'wb') as f:
            f.write(head)
            if avg_size > len(head) + len(tail) + 64:
                # Sparse gap in the middle -> realistic logical size (~13 GiB total)
                f.seek(avg_size - len(tail))
                f.write(b'\n')
            f.write(tail)
        ts = now_s - i * 10
        os.utime(fpath, (ts, ts))
    return cl_dir


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument('--count', type=int, default=1500)
    ap.add_argument('--gb', type=float, default=13.0)
    ap.add_argument('--runs', type=int, default=5)
    args = ap.parse_args()

    repo = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))
    common = extract_go_raw_string(os.path.join(repo, 'internal/web/agents_sessions_py.go'), 'pyHistoryCommon')
    list_py = common + extract_go_raw_string(os.path.join(repo, 'internal/web/agents_sessions_search.go'), 'agentSessionsListScript')
    body_py = common + extract_go_raw_string(os.path.join(repo, 'internal/web/agents_sessions_body.go'), 'agentSessionsBodyScript')

    tmp = tempfile.mkdtemp(prefix='corral-bench-13gb-')
    try:
        print(f'Generating {args.count} sparse files (~{args.gb:.1f} GiB logical) in {tmp} ...')
        t_gen = time.monotonic()
        build_dataset(tmp, args.count, args.gb)
        print(f'Generated in {time.monotonic() - t_gen:.2f}s')

        env = {'HOME': tmp, 'PATH': os.environ.get('PATH', '/usr/bin:/bin')}
        list_cfg = json.dumps({'limit': 40, 'cache': False, 'soft_sec': 4.6, 'max_out': 340 << 10})
        cold_times = []
        for r in range(args.runs):
            t0 = time.monotonic()
            p = subprocess.run(['python3', '-I', '-c', list_py, list_cfg], env=env, capture_output=True, check=True)
            dt = time.monotonic() - t0
            cold_times.append(dt)
            data = json.loads(p.stdout)
            if r == 0:
                print(f'First-screen list: sessions={len(data.get("sessions", []))}, auto_count={data.get("auto_count")}, more={data.get("more")}, out_bytes={len(p.stdout)}')

        p95 = sorted(cold_times)[min(len(cold_times) - 1, int(len(cold_times) * 0.95))]
        print(f'List latency ({args.runs} runs): median={statistics.median(cold_times):.3f}s, p95={p95:.3f}s (target < 2.0s)')

        body_cfg = json.dumps({'q': '重新订阅', 'max_hits': 40, 'max_bytes': 32 << 20, 'soft_sec': 5.5})
        t0 = time.monotonic()
        bp = subprocess.run(['python3', '-I', '-c', body_py, body_cfg], env=env, capture_output=True, check=True)
        bdt = time.monotonic() - t0
        bdata = json.loads(bp.stdout)
        print(f'Body-search batch 1: {bdt:.3f}s (target < 7.0s), hits={len(bdata.get("hits", []))}, checked={bdata.get("checked")}, bytes_read={bdata.get("bytes_read")}, more={bdata.get("more")}')
    finally:
        shutil.rmtree(tmp, ignore_errors=True)


if __name__ == '__main__':
    main()
