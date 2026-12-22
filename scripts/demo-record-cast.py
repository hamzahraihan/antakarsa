#!/usr/bin/env python3
"""Convert a script(1) capture (typescript + timing) into an asciinema v2 cast.

`script -T` writes one line per write: "<delay since last write> <byte count>".
The typescript is the raw terminal output, wrapped in a "Script started" header
and a "Script done" footer. This reads the two files, drops the header/footer,
and re-emits the recorded bytes as asciinema v2 events, so the result plays with
`asciinema play` on any machine that has asciinema.

Usage:
  demo-record-cast.py --typescript T --timing T --out demo.cast \
      [--width 100] [--height 30] [--timestamp UNIX_SECONDS] [--maxdelay S]

--maxdelay caps idle time between events (like `scriptreplay -m`), so a slow
build does not become a minute of dead air in the cast. The typescript and
timing files keep the exact timing either way.
"""

import argparse
import codecs
import json
import sys


def load_typescript(path):
    with open(path, "rb") as f:
        raw = f.read()
    # Drop the "Script started on ..." header line.
    nl = raw.find(b"\n")
    if nl != -1 and raw.startswith(b"Script started on"):
        raw = raw[nl + 1:]
    # Drop the trailing "\nScript done on ..." footer.
    end = raw.rfind(b"Script done on")
    if end != -1:
        raw = raw[:end]
        if raw.endswith(b"\n"):
            raw = raw[:-1]
    return raw


def load_timing(path):
    pairs = []
    with open(path, "r", encoding="utf-8", errors="replace") as f:
        for line in f:
            parts = line.split()
            if len(parts) != 2:
                continue
            try:
                pairs.append((float(parts[0]), int(parts[1])))
            except ValueError:
                continue
    return pairs


def main():
    ap = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    ap.add_argument("--typescript", required=True)
    ap.add_argument("--timing", required=True)
    ap.add_argument("--out", required=True)
    ap.add_argument("--width", type=int, default=100)
    ap.add_argument("--height", type=int, default=30)
    ap.add_argument("--timestamp", type=int, default=0)
    ap.add_argument("--maxdelay", type=float, default=0.0,
                    help="cap idle time between events in seconds (0 = keep exact timing)")
    args = ap.parse_args()

    data = load_typescript(args.typescript)
    timing = load_timing(args.timing)

    header = {
        "version": 2,
        "width": args.width,
        "height": args.height,
        "timestamp": args.timestamp,
        "env": {"SHELL": "/bin/bash", "TERM": "xterm-256color"},
    }

    decoder = codecs.getincrementaldecoder("utf-8")("replace")
    events = []
    pos = 0
    elapsed = 0.0
    for delay, count in timing:
        if args.maxdelay > 0:
            delay = min(delay, args.maxdelay)
        elapsed += delay
        chunk = data[pos:pos + count]
        pos += count
        text = decoder.decode(chunk)
        if text:
            events.append((round(elapsed, 6), "o", text))
    if pos < len(data):
        text = decoder.decode(data[pos:]) + decoder.decode(b"", final=True)
        if text:
            events.append((round(elapsed, 6), "o", text))

    with open(args.out, "w", encoding="utf-8", newline="\n") as f:
        f.write(json.dumps(header) + "\n")
        for t, kind, text in events:
            f.write(json.dumps([t, kind, text]) + "\n")

    sys.stderr.write(
        "wrote %s: %d events, %.1fs\n" % (args.out, len(events), elapsed)
    )


if __name__ == "__main__":
    main()
