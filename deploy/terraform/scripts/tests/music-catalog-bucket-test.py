#!/usr/bin/env python3
"""music-catalog-bucket.py against a stub aws CLI that keeps the bucket in a directory.

The stub stores each object's bytes and, beside them, the SHA-256 S3 would
store: the one the upload sent, which it checks against the bytes as S3 does.
That lets a test replace an object the way a later upload would (new bytes,
their own checksum) while the local feed and clips stay as they were.

Run: python3 deploy/terraform/scripts/tests/music-catalog-bucket-test.py
"""

import base64
import gzip
import hashlib
import json
import os
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path

SCRIPT = Path(__file__).resolve().parents[1] / "music-catalog-bucket.py"

STUB = r"""#!/usr/bin/env python3
import base64, hashlib, json, os, shutil, sys
from pathlib import Path
args = sys.argv[1:]
assert args[0] == "s3api", args
op, rest = args[1], args[2:]
opt = {rest[i]: rest[i + 1] for i in range(len(rest) - 1) if rest[i].startswith("--")}
root = Path(os.environ["STUB_S3"]) / opt["--bucket"]
obj = root / opt.get("--key", "")
sidecar = obj.with_name(obj.name + ".sha256")
if op == "put-object":
    body = Path(opt["--body"]).read_bytes()
    if base64.b64encode(hashlib.sha256(body).digest()).decode() != opt["--checksum-sha256"]:
        sys.exit("BadDigest")
    obj.parent.mkdir(parents=True, exist_ok=True)
    obj.write_bytes(body)
    sidecar.write_text(opt["--checksum-sha256"])
    obj.with_name(obj.name + ".encoding").write_text(opt.get("--content-encoding", ""))
    with open(Path(os.environ["STUB_S3"]) / "puts.log", "a") as log:
        log.write(opt["--key"] + "\n")
    print("{}")
    sys.exit(0)
if not obj.exists():
    print("An error occurred (404) when calling the HeadObject operation: Not Found", file=sys.stderr)
    sys.exit(254)
if op == "get-object":
    shutil.copyfile(obj, rest[-3])  # the outfile, before --output json
print(json.dumps({"ChecksumSHA256": sidecar.read_text()}))
"""


def sha(data: bytes) -> str:
    return hashlib.sha256(data).hexdigest()


class BucketTest(unittest.TestCase):
    def setUp(self):
        self.tmp = Path(tempfile.mkdtemp())
        bin_dir = self.tmp / "bin"
        bin_dir.mkdir()
        (bin_dir / "aws").write_text(STUB)
        (bin_dir / "aws").chmod(0o755)
        self.s3 = self.tmp / "s3"
        self.s3.mkdir()
        self.env = dict(os.environ, PATH=f"{bin_dir}:{os.environ['PATH']}", STUB_S3=str(self.s3))
        self.clips = self.tmp / "clips"
        feed = []
        for tid in (614, 50882):
            member = f"{tid:06d}"[:3] + f"/{tid:06d}.mp3"
            clip = self.clips / member
            clip.parent.mkdir(parents=True, exist_ok=True)
            clip.write_bytes(b"clip %d" % tid)
            feed.append(
                {"path": f"/tracks/{member}", "content_hash": "sha256:" + sha(clip.read_bytes())}
            )
        self.feed = self.tmp / "feed.jsonl"
        self.feed.write_text("".join(json.dumps(r) + "\n" for r in feed))
        self.write_index(self.feed.read_bytes())

    def write_index(self, built_from: bytes):
        doc = {"feed_sha256": "sha256:" + sha(built_from), "tracks": []}
        (self.tmp / "index.json.gz").write_bytes(gzip.compress(json.dumps(doc).encode(), mtime=0))

    def run_script(self, *args):
        return subprocess.run(
            [sys.executable, str(SCRIPT), *args], env=self.env, capture_output=True, text=True
        )

    def upload(self):
        return self.run_script(
            "upload", "--bucket", "b", "--feed", str(self.feed), "--clips", str(self.clips)
        )

    def puts(self):
        log = self.s3 / "puts.log"
        return log.read_text().splitlines() if log.exists() else []

    def test_upload_then_verify_then_a_second_upload_sends_nothing(self):
        r = self.upload()
        self.assertEqual(r.returncode, 0, r.stderr)
        self.assertEqual(
            self.puts()[-2:],
            ["feed/feed.jsonl", "feed/index.json"],
            "the feed and then the index go last",
        )
        self.assertEqual(
            sorted(self.puts()[:-2]), ["tracks/000/000614.mp3", "tracks/050/050882.mp3"]
        )
        self.assertEqual((self.s3 / "b/feed/index.json.encoding").read_text(), "gzip")
        self.assertEqual((self.s3 / "b/feed/feed.jsonl.encoding").read_text(), "")
        self.assertIn("verified the feed, its 2 object(s) and its index", r.stderr)
        r = self.upload()
        self.assertEqual(r.returncode, 0, r.stderr)
        self.assertEqual(len(self.puts()), 4, "the second run uploaded again")
        out = self.tmp / "verified.jsonl"
        r = self.run_script("verify", "--bucket", "b", "--out", str(out))
        self.assertEqual(r.returncode, 0, r.stderr)
        self.assertEqual(out.read_bytes(), self.feed.read_bytes())

    def test_verify_fails_on_a_replaced_object_with_local_files_unchanged(self):
        self.assertEqual(self.upload().returncode, 0)
        obj = self.s3 / "b/tracks/050/050882.mp3"
        obj.write_bytes(b"other bytes")
        obj.with_name(obj.name + ".sha256").write_text(
            base64.b64encode(hashlib.sha256(b"other bytes").digest()).decode()
        )
        out = self.tmp / "verified.jsonl"
        r = self.run_script("verify", "--bucket", "b", "--out", str(out))
        self.assertEqual(r.returncode, 1)
        self.assertIn("tracks/050/050882.mp3: stored SHA-256", r.stderr)
        self.assertFalse(out.exists(), "a failed verify wrote the feed")

    def test_verify_fails_on_a_missing_object(self):
        self.assertEqual(self.upload().returncode, 0)
        (self.s3 / "b/tracks/000/000614.mp3").unlink()
        r = self.run_script("verify", "--bucket", "b")
        self.assertEqual(r.returncode, 1)
        self.assertIn("tracks/000/000614.mp3: An error occurred (404)", r.stderr)

    def test_verify_fails_on_an_empty_bucket(self):
        r = self.run_script("verify", "--bucket", "b")
        self.assertEqual(r.returncode, 1)
        self.assertIn("feed/feed.jsonl could not be read", r.stderr)

    def test_verify_fails_on_an_index_built_from_another_feed(self):
        self.write_index(b"an older feed\n")
        r = self.upload()
        self.assertEqual(r.returncode, 1)
        self.assertIn(
            "feed/index.json was built from feed sha256:" + sha(b"an older feed\n"), r.stderr
        )
        self.write_index(self.feed.read_bytes())
        self.assertEqual(self.upload().returncode, 0, "a rebuilt index does not pass")

    def test_verify_fails_on_a_missing_index(self):
        self.assertEqual(self.upload().returncode, 0)
        out = self.tmp / "verified.jsonl"
        (self.s3 / "b/feed/index.json").unlink()
        r = self.run_script("verify", "--bucket", "b", "--out", str(out))
        self.assertEqual(r.returncode, 1)
        self.assertIn("feed/index.json could not be read", r.stderr)
        self.assertFalse(out.exists(), "a failed verify wrote the feed")

    def test_verify_fails_on_an_index_that_is_not_gzip_json(self):
        self.assertEqual(self.upload().returncode, 0)
        obj = self.s3 / "b/feed/index.json"
        for body in (b"{}", gzip.compress(b'{"feed_sha256": null}')):
            obj.write_bytes(body)
            obj.with_name(obj.name + ".sha256").write_text(
                base64.b64encode(hashlib.sha256(body).digest()).decode()
            )
            r = self.run_script("verify", "--bucket", "b")
            self.assertEqual(r.returncode, 1)
            self.assertIn("is not a gzip JSON index with a feed_sha256", r.stderr)
            self.assertNotIn("Traceback", r.stderr)

    def test_upload_refuses_a_feed_without_its_index(self):
        (self.tmp / "index.json.gz").unlink()
        r = self.upload()
        self.assertNotEqual(r.returncode, 0)
        self.assertIn("no index beside the feed", r.stderr)
        self.assertEqual(self.puts(), [])

    def test_upload_refuses_a_local_clip_that_does_not_match_the_feed(self):
        (self.clips / "000/000614.mp3").write_bytes(b"changed")
        r = self.upload()
        self.assertNotEqual(r.returncode, 0)
        self.assertEqual(self.puts(), [])


if __name__ == "__main__":
    unittest.main()
