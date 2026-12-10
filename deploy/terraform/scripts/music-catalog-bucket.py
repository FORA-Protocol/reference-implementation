#!/usr/bin/env python3
"""Upload the music catalog's clips, feed and index to its bucket, and verify what the bucket holds.

Usage:
  music-catalog-bucket.py upload --bucket B --feed FEED --clips DIR
  music-catalog-bucket.py verify --bucket B [--out FILE]

The bucket is the demo-aws stack's music_audio_bucket output. A clip's key is
its feed record's path without the leading slash (tracks/<3 digits>/<6
digits>.mp3, the clip directory's own layout); the feed's key is
feed/feed.jsonl. The index the music site's search page loads is the
index.json.gz the feed script writes beside the feed; its key is
feed/index.json, stored gzip-compressed with Content-Encoding gzip, so a
browser receives it compressed and decodes it. Every object goes up in one PutObject carrying its SHA-256,
which S3 checks on receipt and stores as the object's checksum. One PUT and not
a multipart upload, so the stored checksum is the hash of the whole object and
not a checksum of its parts.

upload reads every object's stored checksum first and uploads only the objects
that are missing or differ, so a second run uploads nothing. The clips go
first, then the feed, then the index, so neither the feed nor the index is in
the bucket before what it names. Then it runs verify.

verify reads the bucket only, never the local files: it downloads the feed,
checks the download against the feed object's stored checksum, then reads the
stored checksum of every object the feed names and compares it with the
record's content hash. A missing object, a missing checksum or a different one
fails it. Then it downloads the index, checks it against its stored checksum
and compares the feed SHA-256 the index records with the feed's: an index
that is missing, unreadable or built from another feed fails it too. With --out it writes the verified feed there, for the seed to push.

Needs the aws CLI with credentials for the bucket.
"""

from __future__ import annotations

import argparse
import base64
import gzip
import hashlib
import json
import subprocess
import sys
import tempfile
from concurrent.futures import ThreadPoolExecutor
from pathlib import Path

FEED_KEY = "feed/feed.jsonl"
INDEX_KEY = "feed/index.json"
INDEX_FILE = "index.json.gz"  # beside the feed, as the feed script writes it
WORKERS = 16


def aws(*args: str) -> subprocess.CompletedProcess:
    return subprocess.run(
        ["aws", "s3api", *args, "--output", "json"], capture_output=True, text=True
    )


def b64_of_hex(digest: str) -> str:
    return base64.b64encode(bytes.fromhex(digest)).decode()


def sha256_b64(path: Path) -> str:
    h = hashlib.sha256()
    with path.open("rb") as f:
        for block in iter(lambda: f.read(1 << 20), b""):
            h.update(block)
    return base64.b64encode(h.digest()).decode()


def stored_checksum(bucket: str, key: str) -> tuple[str | None, str]:
    """The object's stored SHA-256 (base64), or None and the reason there is none."""
    r = aws("head-object", "--bucket", bucket, "--key", key, "--checksum-mode", "ENABLED")
    if r.returncode != 0:
        return None, r.stderr.strip() or f"head-object exited {r.returncode}"
    value = json.loads(r.stdout).get("ChecksumSHA256")
    return (value, "") if value else (None, "the object has no SHA-256 checksum")


def put(bucket: str, key: str, path: Path, checksum: str, headers: tuple[str, ...]) -> None:
    r = aws(
        "put-object", "--bucket", bucket, "--key", key, "--body", str(path), *headers,
        "--checksum-algorithm", "SHA256", "--checksum-sha256", checksum,
    )  # fmt: skip
    if r.returncode != 0:
        raise RuntimeError(f"upload s3://{bucket}/{key}: {r.stderr.strip()}")


def records(feed: Path) -> list[dict]:
    with feed.open() as f:
        return [json.loads(line) for line in f if line.strip()]


def expected(record: dict) -> tuple[str, str]:
    """The object key a record names and the SHA-256 (base64) its object must have."""
    method, _, digest = record["content_hash"].partition(":")
    if method != "sha256" or not digest:
        raise ValueError(
            f"{record['path']}: content_hash {record['content_hash']!r} is not sha256:<hex>"
        )
    return record["path"].lstrip("/"), b64_of_hex(digest)


def upload_if_needed(bucket: str, key: str, path: Path, checksum: str, *headers: str) -> bool:
    if stored_checksum(bucket, key)[0] == checksum:
        return False
    put(bucket, key, path, checksum, headers)
    return True


def upload(bucket: str, feed: Path, clips: Path) -> int:
    index = feed.with_name(INDEX_FILE)
    if not index.is_file():
        raise ValueError(
            f"{index}: no index beside the feed; the catalog build writes it with the feed"
        )
    jobs = [
        (key, clips / key.removeprefix("tracks/"), checksum)
        for key, checksum in map(expected, records(feed))
    ]
    for key, path, checksum in jobs:
        if sha256_b64(path) != checksum:
            raise ValueError(f"{path}: the local clip does not match its record's content hash")
    with ThreadPoolExecutor(WORKERS) as pool:
        sent = sum(
            pool.map(
                lambda j: upload_if_needed(
                    bucket, j[0], j[1], j[2], "--content-type", "audio/mpeg"
                ),
                jobs,
            )
        )
    sent += upload_if_needed(
        bucket, FEED_KEY, feed, sha256_b64(feed), "--content-type", "application/x-ndjson"
    )
    sent += upload_if_needed(
        bucket,
        INDEX_KEY,
        index,
        sha256_b64(index),
        "--content-type",
        "application/json",
        "--content-encoding",
        "gzip",
    )
    print(
        f"uploaded {sent} object(s), {len(jobs) + 2 - sent} already in s3://{bucket}",
        file=sys.stderr,
    )
    return verify(bucket, None)


def check_object(bucket: str, key: str, checksum: str) -> str | None:
    stored, reason = stored_checksum(bucket, key)
    if stored is None:
        return f"{key}: {reason}"
    if stored != checksum:
        return f"{key}: stored SHA-256 {stored} is not the record's {checksum}"
    return None


def download(bucket: str, key: str, dest: Path) -> str | None:
    """Download the object to dest; the reason it failed, or None when the bytes match its stored SHA-256."""
    r = aws("get-object", "--bucket", bucket, "--key", key, "--checksum-mode", "ENABLED", str(dest))
    if r.returncode != 0:
        return f"s3://{bucket}/{key} could not be read: {r.stderr.strip()}"
    stored = json.loads(r.stdout).get("ChecksumSHA256")
    if stored != sha256_b64(dest):
        return f"s3://{bucket}/{key}: download does not match its stored SHA-256 ({stored})"
    return None


def check_index(bucket: str, tmp: Path, feed_checksum: str) -> str | None:
    """The reason the bucket's index does not belong to its feed, or None."""
    index = tmp / INDEX_FILE
    problem = download(bucket, INDEX_KEY, index)
    if problem:
        return problem
    try:
        recorded = json.loads(gzip.decompress(index.read_bytes()))["feed_sha256"]
        built_from = b64_of_hex(recorded.removeprefix("sha256:"))
    except (OSError, ValueError, KeyError, TypeError, AttributeError) as e:
        return f"s3://{bucket}/{INDEX_KEY} is not a gzip JSON index with a feed_sha256: {e}"
    if built_from != feed_checksum:
        return f"s3://{bucket}/{INDEX_KEY} was built from feed {recorded}, not the feed in the bucket ({feed_checksum})"
    return None


def verify(bucket: str, out: Path | None) -> int:
    with tempfile.TemporaryDirectory() as tmp:
        feed = Path(tmp) / "feed.jsonl"
        problem = download(bucket, FEED_KEY, feed)
        if problem:
            print(problem, file=sys.stderr)
            return 1
        wanted = [expected(rec) for rec in records(feed)]
        with ThreadPoolExecutor(WORKERS) as pool:
            problems = [p for p in pool.map(lambda w: check_object(bucket, *w), wanted) if p]
        for p in problems:
            print(p, file=sys.stderr)
        if problems or not wanted:
            print(
                f"verify FAILED: {len(problems)} of {len(wanted)} object(s) in s3://{bucket}",
                file=sys.stderr,
            )
            return 1
        problem = check_index(bucket, Path(tmp), sha256_b64(feed))
        if problem:
            print(problem, file=sys.stderr)
            return 1
        if out:
            out.write_bytes(feed.read_bytes())
    print(
        f"verified the feed, its {len(wanted)} object(s) and its index in s3://{bucket}",
        file=sys.stderr,
    )
    return 0


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    sub = parser.add_subparsers(dest="command", required=True)
    up = sub.add_parser("upload", help="upload what is missing or differs, then verify")
    up.add_argument("--bucket", required=True)
    up.add_argument("--feed", type=Path, required=True)
    up.add_argument("--clips", type=Path, required=True)
    ver = sub.add_parser("verify", help="verify the bucket against the feed it holds")
    ver.add_argument("--bucket", required=True)
    ver.add_argument("--out", type=Path, help="write the verified feed here")
    args = parser.parse_args(argv)
    if args.command == "upload":
        return upload(args.bucket, args.feed, args.clips)
    return verify(args.bucket, args.out)


if __name__ == "__main__":
    sys.exit(main())
