# A Debian or Ubuntu with systemd as a fresh machine has it, and two users the station can run as: root and an ordinary one.
ARG BASE=debian:13
FROM ${BASE}
RUN apt-get update \
  && DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends systemd dbus libpam-systemd python3 python3-apt sudo \
  && systemctl mask getty.target console-getty.service systemd-udevd.service systemd-networkd.service systemd-resolved.service
RUN useradd --create-home --shell /bin/bash worker && echo 'worker ALL=(ALL) NOPASSWD: ALL' > /etc/sudoers.d/worker
# Claude Code's place is taken by a program that knows nothing: `spanwire install` only looks whether it is there.
RUN for home in /root /home/worker; do mkdir -p "$home/.local/bin" && printf '#!/bin/sh\nexit 1\n' > "$home/.local/bin/claude" && chmod +x "$home/.local/bin/claude"; done \
  && chown -R worker:worker /home/worker
# Without --privileged: the container mounts its own cgroup tree writable for systemd and sees nothing of the host's.
CMD ["/bin/sh", "-c", "umount /sys/fs/cgroup; mount -t cgroup2 none /sys/fs/cgroup && exec /lib/systemd/systemd"]
