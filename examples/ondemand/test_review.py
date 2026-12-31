import os
from pathlib import Path
import subprocess
import sys
import unittest


def review(pr, limit):
    return subprocess.run(
        [sys.executable, "-B", str(Path(__file__).with_name("review.py")), f"--max-lines={limit}"],
        env={**os.environ, "PULL_REQUEST": pr},
        capture_output=True,
        text=True,
    )


class ReviewTest(unittest.TestCase):
    def test_sample_run(self):
        result = review("kohort#42", 100)
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(result.stdout, "kohort#42: 106 changed lines (+82 -24), limit 100: large\n")

    def test_at_limit(self):
        result = review("kohort#43", 15)
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn("15 changed lines (+12 -3), limit 15: within limit", result.stdout)

    def test_unknown_pull_request(self):
        result = review("kohort#99", 100)
        self.assertEqual(result.returncode, 2)
        self.assertIn("PULL_REQUEST", result.stderr)

    def test_negative_limit(self):
        result = review("kohort#42", -1)
        self.assertEqual(result.returncode, 2)
        self.assertIn("nonnegative", result.stderr)
