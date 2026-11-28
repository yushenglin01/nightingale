"""A login PTY, with bytes relayed only over private parent pipes."""
import errno
import os
import pty
import select
import subprocess
import sys

master, slave = pty.openpty()
child = subprocess.Popen(sys.argv[1:], stdin=slave, stdout=slave, stderr=slave, close_fds=True)
os.close(slave)
try:
    while True:
        ready, _, _ = select.select([master, sys.stdin.buffer], [], [], 1)
        for source in ready:
            if source == master:
                try:
                    data = os.read(master, 8192)
                except OSError as exc:
                    if exc.errno == errno.EIO:
                        sys.exit(child.wait())
                    raise
                if not data:
                    sys.exit(child.wait())
                sys.stdout.buffer.write(data)
                sys.stdout.buffer.flush()
            else:
                data = os.read(sys.stdin.fileno(), 8192)
                if not data:
                    child.terminate()
                    sys.exit(1)
                os.write(master, data)
finally:
    os.close(master)
    if child.poll() is None:
        child.terminate()
