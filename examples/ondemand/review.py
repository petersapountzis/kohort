"""Check PR size against a threshold using offline diff statistics."""

import argparse
import os

# Sample additions and deletions, as reported by a source control provider.
DIFF_STATS = {"kohort#42": (82, 24), "kohort#43": (12, 3)}


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("--max-lines", type=int, required=True)
    args = parser.parse_args()
    if args.max_lines < 0:
        parser.error("--max-lines must be nonnegative")

    pr = os.environ.get("PULL_REQUEST")
    if pr not in DIFF_STATS:
        parser.error("PULL_REQUEST must identify a sample PR (kohort#42 or kohort#43)")

    additions, deletions = DIFF_STATS[pr]
    total = additions + deletions
    verdict = "large" if total > args.max_lines else "within limit"
    print(f"{pr}: {total} changed lines (+{additions} -{deletions}), limit {args.max_lines}: {verdict}")


if __name__ == "__main__":
    main()
