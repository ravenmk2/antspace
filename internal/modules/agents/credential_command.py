# Keep anonymous, non-inheritable file descriptors open only for this command.
# OpenSSH closes inherited descriptors before opening the identity path.
import base64
import os
import subprocess
import sys

try:
    for arg in sys.argv[2:]:
        encoding, _, name = arg.rpartition(":")
        data = os.environb.pop(os.fsencode(name))
        if encoding == "base64":
            data = base64.b64decode(data, validate=True)
        fd = os.memfd_create("credential", os.MFD_CLOEXEC)
        os.fchmod(fd, 0o600)
        with os.fdopen(fd, "wb", closefd=False) as stream:
            stream.write(data)
        os.environ[name] = f"/proc/{os.getpid()}/fd/{fd}"
    status = subprocess.call(["/bin/sh", "-c", sys.argv[1]], stdin=subprocess.DEVNULL)
except (AttributeError, OSError, KeyError, ValueError):
    sys.exit("Credential file setup failed")
sys.exit(status if status >= 0 else 128 - status)
