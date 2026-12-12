# Keep anonymous, non-inheritable file descriptors open only for this command.
# OpenSSH closes inherited descriptors before opening the identity path.
import os
import subprocess
import sys

try:
    for name in sys.argv[2:]:
        key = os.environb.pop(os.fsencode(name))
        fd = os.memfd_create("identity", os.MFD_CLOEXEC)
        os.fchmod(fd, 0o600)
        with os.fdopen(fd, "wb", closefd=False) as stream:
            stream.write(key)
        os.environ[name] = f"/proc/{os.getpid()}/fd/{fd}"
    status = subprocess.call(["/bin/sh", "-c", sys.argv[1]], stdin=subprocess.DEVNULL)
except (AttributeError, OSError, KeyError):
    sys.exit("SSH identity setup failed")
sys.exit(status if status >= 0 else 128 - status)
