"""Lock helper for the Go lock interoperability test, using the old CLI's lock library, filelock.

    python -I pylock.py hold <path>   acquire, print "locked", wait for a line on stdin, release,
                                      print "released"
    python -I pylock.py try <path>    FileLock(timeout=0): print "acquired" or "timeout"
"""
import sys

from filelock import FileLock, Timeout

mode, path = sys.argv[1], sys.argv[2]
lock = FileLock(path, timeout=0)
if mode == "hold":
    with lock:
        print("locked", flush=True)
        sys.stdin.readline()
    print("released", flush=True)
else:
    try:
        with lock:
            print("acquired", flush=True)
    except Timeout:
        print("timeout", flush=True)
