#!/usr/bin/env bash
# The recipe of the Salvo system image.
#
# The engine starts a stock Ubuntu 24.04 server (amd64 or arm64; Hetzner, Azure
# or Google Cloud), uploads the agent to /usr/local/bin/salvo-agent, runs this
# script as root, and saves the disk as an image.
#
# The image holds the operating system and system packages only. It holds no
# secrets and nothing personal. Everything personal lives in /home, and /home
# is the volume, which the agent mounts at each boot.
#
# With SALVO_LIVE=1 the script installs the same packages on a machine that is
# in use: the first server of a new account starts from the stock image, and
# nobody waits for an image. Then /home and the folders of Tailscale and Docker
# are the user's volume. Such a run must never empty a folder, and it leaves
# the network, SSH logins and the kernel as they are.
#
# Input:
#   SALVO_EXTRA_PACKAGES   apt packages to add, separated by spaces
#   SALVO_LIVE             1 on a machine that is in use
#   SALVO_CLOUD            the cloud, for example hetzner
#   /root/salvo-extra.sh   an optional script from the engine with the system
#                          parts of the user's tools. It runs near the end.
#
# Lines that start with "==> " are the steps that the CLI shows.
set -euo pipefail

step() { echo "==> $*"; }
die() {
  echo "The image build failed: $*" >&2
  exit 1
}

[ "$(id -u)" = 0 ] || die "this script must run as root."
[ -x /usr/local/bin/salvo-agent ] || die "/usr/local/bin/salvo-agent is missing. The engine uploads it before the recipe."
. /etc/os-release
[ "${ID:-}" = ubuntu ] || die "this is ${PRETTY_NAME:-not Ubuntu}. The recipe needs Ubuntu 24.04."

case "$(uname -m)" in
  x86_64) arch=amd64 ;;
  aarch64 | arm64) arch=arm64 ;;
  *) die "the architecture $(uname -m) is not supported." ;;
esac

SALVO_USER=salvo
SALVO_UID=1000
EXTRA_SCRIPT=/root/salvo-extra.sh
LIVE="${SALVO_LIVE:-}"
CLOUD="${SALVO_CLOUD:-}"
export DEBIAN_FRONTEND=noninteractive
export NEEDRESTART_MODE=a NEEDRESTART_SUSPEND=1

# apt waits for a lock instead of failing, and keeps config files that the
# cloud changed.
apt_get() {
  apt-get -y -q \
    -o DPkg::Lock::Timeout=600 \
    -o Dpkg::Options::=--force-confdef \
    -o Dpkg::Options::=--force-confold \
    -o Dpkg::Options::=--force-unsafe-io \
    "$@"
}

# Fetch a URL with retries. A package server can fail for a moment.
fetch() { curl -fsSL --proto '=https' --tlsv1.2 --retry 5 --retry-delay 3 --retry-all-errors --connect-timeout 20 "$@"; }

step "Waiting for the first boot to finish"
# cloud-init can still install packages on a new server. Let it finish, so
# that it does not hold the lock of apt.
if command -v cloud-init >/dev/null; then
  timeout 600 cloud-init status --wait >/dev/null 2>&1 || true
fi
# The daily update jobs would run on every new server, use the processors for
# minutes, and look like work to the idle rule. A Salvo server lives for
# hours; `salvo bake` is how it gets updates.
systemctl disable --now apt-daily.timer apt-daily-upgrade.timer >/dev/null 2>&1 || true
systemctl stop unattended-upgrades.service apt-daily.service apt-daily-upgrade.service >/dev/null 2>&1 || true
systemctl mask apt-daily.service apt-daily-upgrade.service >/dev/null 2>&1 || true

# The index of the manual pages takes many seconds after each install.
echo "man-db man-db/auto-update boolean false" | debconf-set-selections 2>/dev/null || true
rm -f /var/lib/man-db/auto-update

step "Adding package sources"
# All sources first, then one update and one install. That is much faster than
# one after the other. The three keys come at the same time.
. /etc/os-release
keyrings=/etc/apt/keyrings
install -d -m 755 "$keyrings"
fetch https://cli.github.com/packages/githubcli-archive-keyring.gpg -o "$keyrings/githubcli-archive-keyring.gpg" &
pid_gh=$!
fetch https://deb.nodesource.com/gpgkey/nodesource.gpg.key -o "$keyrings/nodesource.asc" &
pid_node=$!
fetch "https://pkgs.tailscale.com/stable/ubuntu/$VERSION_CODENAME.noarmor.gpg" -o /usr/share/keyrings/tailscale-archive-keyring.gpg &
pid_ts=$!
wait "$pid_gh" || die "the key of the GitHub CLI did not load."
wait "$pid_node" || die "the key of Node.js did not load."
wait "$pid_ts" || die "the key of Tailscale did not load."
chmod 644 "$keyrings/githubcli-archive-keyring.gpg" "$keyrings/nodesource.asc" /usr/share/keyrings/tailscale-archive-keyring.gpg
echo "deb [arch=$arch signed-by=$keyrings/githubcli-archive-keyring.gpg] https://cli.github.com/packages stable main" \
  >/etc/apt/sources.list.d/github-cli.list
# The setup script of NodeSource names the version that is LTS now.
node_major="$(fetch https://deb.nodesource.com/setup_lts.x | sed -n 's/^NODE_VERSION="\([0-9]*\)\.x"$/\1/p' | head -n1 || true)"
echo "deb [arch=$arch signed-by=$keyrings/nodesource.asc] https://deb.nodesource.com/node_${node_major:-24}.x nodistro main" \
  >/etc/apt/sources.list.d/nodesource.list
echo "deb [signed-by=/usr/share/keyrings/tailscale-archive-keyring.gpg] https://pkgs.tailscale.com/stable/ubuntu $VERSION_CODENAME main" \
  >/etc/apt/sources.list.d/tailscale.list
# Ubuntu has a nodejs package too. The one from NodeSource must win.
printf 'Package: nodejs\nPin: origin deb.nodesource.com\nPin-Priority: 600\n' >/etc/apt/preferences.d/nodesource
apt_get update

# Docker keeps its images in containerd. The agent puts containerd's store on
# the server's own disk (/scratch) and Docker's own folder on the volume. So
# named volumes stay, and images download again on a new server. The file must
# be there before Docker starts for the first time.
mkdir -p /etc/docker
if [ ! -s /etc/docker/daemon.json ]; then
  cat >/etc/docker/daemon.json <<'EOF'
{
  "features": { "containerd-snapshotter": true }
}
EOF
fi

# On a machine that is in use, packages that are there stay as they are: a new
# SSH server or a new kernel would get in the way of the user.
keep=""
[ -z "$LIVE" ] || keep="--no-upgrade"
if [ -z "$LIVE" ]; then
  step "Installing system updates"
  apt_get upgrade --with-new-pkgs
fi

step "Installing Docker, Node.js, Tailscale and the base packages"
# shellcheck disable=SC2086
apt_get install $keep \
  ca-certificates curl wget gnupg git rsync unzip zip jq \
  build-essential pkg-config libssl-dev \
  zsh tmux htop ripgrep fd-find fzf bat direnv \
  python3-venv python3-pip sqlite3 fio \
  e2fsprogs util-linux psmisc openssh-server sudo cloud-guest-utils \
  docker.io docker-compose-v2 docker-buildx \
  tailscale gh nodejs
# Ubuntu installs these two under other names.
[ -e /usr/local/bin/fd ] || ln -s "$(command -v fdfind)" /usr/local/bin/fd
[ -e /usr/local/bin/bat ] || ln -s "$(command -v batcat)" /usr/local/bin/bat

# `npm install -g` must land on the volume, not on the server's own disk.
# npm reads its global config from <prefix of node>/etc/npmrc, which is
# /usr/etc/npmrc for this package. /etc/npmrc is where people look for it.
cat >/etc/npmrc <<'EOF'
# Written by the Salvo image recipe. Global packages go to the home folder,
# because only /home outlives the server.
prefix=${HOME}/.local
EOF
mkdir -p /usr/etc
ln -sfn /etc/npmrc /usr/etc/npmrc

step "Installing uv"
if ! command -v uv >/dev/null; then
  # "Unmanaged" puts the two programs into the folder and changes no shell
  # profile.
  fetch https://astral.sh/uv/install.sh | env UV_UNMANAGED_INSTALL=/usr/local/bin sh >/dev/null
fi

if [ -n "${SALVO_EXTRA_PACKAGES:-}" ]; then
  step "Installing extra packages: $SALVO_EXTRA_PACKAGES"
  # shellcheck disable=SC2086
  set -- $SALVO_EXTRA_PACKAGES
  for pkg in "$@"; do
    case "$pkg" in
      [a-z0-9]*) ;;
      *) die "\"$pkg\" is not a package name." ;;
    esac
    case "$pkg" in
      *[!a-z0-9+.-]*) die "\"$pkg\" is not a package name." ;;
    esac
  done
  # shellcheck disable=SC2086
  apt_get install $keep "$@"
fi

if [ -f "$EXTRA_SCRIPT" ]; then
  step "Installing the system parts of your tools"
  bash "$EXTRA_SCRIPT" || die "the script for the system parts of the tools failed."
fi

step "Making the account"
if [ -n "$LIVE" ]; then
  # The agent made the account at the first boot, under the user's own name.
  SALVO_USER="$(getent passwd "$SALVO_UID" | cut -d: -f1)"
  [ -n "$SALVO_USER" ] || die "this machine has no account with uid $SALVO_UID."
fi
# The volume expects its owner at uid 1000. A stock image can have another
# account there: the default user of the cloud, or the admin account that the
# engine is logged in with right now.
other="$(getent passwd "$SALVO_UID" | cut -d: -f1 || true)"
if [ -n "$other" ] && [ "$other" != "$SALVO_USER" ]; then
  if pgrep -u "$SALVO_UID" >/dev/null 2>&1; then
    # The account is in use, so it cannot be removed, and usermod refuses to
    # change it. Give it the next free number in the account files. Its
    # running programs go on, and its next login uses the new number.
    new="$SALVO_UID"
    while getent passwd "$new" >/dev/null || getent group "$new" >/dev/null; do new=$((new + 1)); done
    other_gid="$(getent passwd "$other" | cut -d: -f4)"
    other_home="$(getent passwd "$other" | cut -d: -f6)"
    other_group="$(getent group "$other_gid" | cut -d: -f1)"
    cp -p /etc/passwd /etc/passwd.salvo-bak
    cp -p /etc/group /etc/group.salvo-bak
    if [ "$other_gid" = "$SALVO_UID" ] && [ -n "$other_group" ]; then
      sed -i -E "s/^(${other_group}:[^:]*):${SALVO_UID}:/\1:${new}:/" /etc/group
      sed -i -E "s/^(${other}:[^:]*):${SALVO_UID}:${SALVO_UID}:/\1:${new}:${new}:/" /etc/passwd
      new_gid="$new"
    else
      sed -i -E "s/^(${other}:[^:]*):${SALVO_UID}:/\1:${new}:/" /etc/passwd
      new_gid="$other_gid"
    fi
    rm -f /etc/passwd.salvo-bak /etc/group.salvo-bak
    [ "$(id -u "$other")" = "$new" ] || die "could not move the account $other away from uid $SALVO_UID."
    if [ -d "$other_home" ]; then chown -R -h "$new:$new_gid" "$other_home"; fi
    echo "Moved the account $other from uid $SALVO_UID to $new."
  else
    userdel -r "$other" 2>/dev/null || userdel "$other"
    echo "Removed the stock account $other."
  fi
fi
# A group can sit on the number too.
stale_group="$(getent group "$SALVO_UID" | cut -d: -f1 || true)"
if [ -n "$stale_group" ] && [ "$stale_group" != "$SALVO_USER" ]; then
  new="$SALVO_UID"
  while getent passwd "$new" >/dev/null || getent group "$new" >/dev/null; do new=$((new + 1)); done
  groupmod -g "$new" "$stale_group"
fi
getent group "$SALVO_USER" >/dev/null || groupadd -g "$SALVO_UID" "$SALVO_USER"
# No home folder here: /home is the volume, and the agent makes the folder on
# it at the first boot. The agent also renames the account to the name in the
# machine config. Sudo without a password comes from `salvo-agent install`,
# by the number, so it survives the rename.
id "$SALVO_USER" >/dev/null 2>&1 ||
  useradd -M -d "/home/$SALVO_USER" -u "$SALVO_UID" -g "$SALVO_USER" -s /bin/bash "$SALVO_USER"
usermod -aG sudo,docker "$SALVO_USER"
[ "$(id -u "$SALVO_USER")" = "$SALVO_UID" ] || die "the account $SALVO_USER does not have uid $SALVO_UID."

# ~/.local/bin comes first, so tools that the user installs on the volume win
# over the ones in the image.
cat >/etc/profile.d/salvo.sh <<'EOF'
# Written by the Salvo image recipe.
case ":$PATH:" in
  *":$HOME/.local/bin:"*) ;;
  *) PATH="$HOME/.local/bin:$PATH" ;;
esac
export PATH
EOF
# zsh does not read /etc/profile.d.
if [ -d /etc/zsh ] && ! grep -q 'Salvo image recipe' /etc/zsh/zshenv 2>/dev/null; then
  cat >>/etc/zsh/zshenv <<'EOF'

# Written by the Salvo image recipe.
case ":$PATH:" in
  *":$HOME/.local/bin:"*) ;;
  *) PATH="$HOME/.local/bin:$PATH" ;;
esac
export PATH
EOF
fi

# A command over SSH (`ssh <machine> <command>`) reads no shell profile, and
# neither does a service of the user. Both take their PATH from the two files
# below. The path in pam_env.conf can name the home folder; the one in
# /etc/environment cannot, and it would win, so it moves.
path_rest="/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin:/usr/games:/usr/local/games:/snap/bin"
if ! grep -q 'Salvo image recipe' /etc/security/pam_env.conf 2>/dev/null; then
  sed -i -E 's|^PATH=|# The Salvo image recipe moved PATH to /etc/security/pam_env.conf: |' /etc/environment 2>/dev/null || true
  cat >>/etc/security/pam_env.conf <<EOF

# Written by the Salvo image recipe. ~/.local/bin comes first for every
# login, also for a command over SSH that reads no shell profile.
PATH DEFAULT=@{HOME}/.local/bin:$path_rest
EOF
fi
mkdir -p /etc/environment.d
# The name sorts after 99-environment.conf, so this line wins.
echo "PATH=\${HOME}/.local/bin:$path_rest" >/etc/environment.d/999-salvo.conf

if [ -n "$LIVE" ]; then
  # Everything below is for a disk that becomes an image. Here the state of
  # Tailscale and Docker is on the user's volume, and it stays.
  rm -f "$EXTRA_SCRIPT"
  systemctl enable --now tailscaled.service containerd.service docker.service >/dev/null 2>&1 || true
  mkdir -p /etc/salvo
  printf '%s %s live\n' "$(date -u +%Y-%m-%dT%H:%MZ)" "$arch" >/etc/salvo/baked
  # The boot hook opened SSH before the system was up. Hand it over to its
  # normal service now, and not at the start of this script: that is the moment
  # when the user connects. Everything slow comes first, so the port is closed
  # for an instant only. Open connections stay.
  if [ -s /run/salvo-early-sshd.pid ]; then
    systemctl disable ssh.socket >/dev/null 2>&1 || true
    systemctl enable ssh.service >/dev/null 2>&1 || true
    kill "$(cat /run/salvo-early-sshd.pid)" 2>/dev/null || true
    systemctl restart ssh.service
    rm -f /run/salvo-early-sshd.pid
  fi
  step "The system packages are ready"
  exit 0
fi

step "Installing the Salvo agent"
# Tailscale and Docker keep their state on the volume. Stop them and empty
# their folders, so that the image holds no identity and no data. They start
# again on a server with a volume, after `salvo-agent prepare`.
systemctl disable --now tailscaled.service docker.service docker.socket containerd.service >/dev/null 2>&1 || true
rm -rf /var/lib/tailscale /var/lib/docker /var/lib/containerd
mkdir -p /var/lib/tailscale /var/lib/docker /var/lib/containerd
/usr/local/bin/salvo-agent install
systemctl enable tailscaled.service containerd.service docker.service >/dev/null 2>&1
mkdir -p /etc/salvo
printf '%s %s\n' "$(date -u +%Y-%m-%dT%H:%MZ)" "$arch" >/etc/salvo/baked

if [ "$CLOUD" = hetzner ]; then
  # A server that starts from the image is ready when SSH answers, and the
  # user waits for that. On the stock image, cloud-init, the wait for the
  # network and snapd take most of the boot. The agent does what is left of
  # cloud-init's work (see finishLeanBoot in internal/agent/bootstrap.go).
  step "Making the boot fast"
  apt_get purge snapd >/dev/null 2>&1 || true
  rm -rf /snap /var/snap /var/lib/snapd /var/cache/snapd /root/snap
  # DHCP for the one network card, without the hardware address of the build
  # server. The names of Docker's own cards do not match.
  rm -f /etc/netplan/*.yaml
  cat >/etc/systemd/network/10-salvo.network <<'EOF'
# Written by the Salvo image recipe. The agent adds the IPv6 address.
[Match]
Name=en* eth*

[Network]
DHCP=ipv4
LinkLocalAddressing=ipv6
IPv6AcceptRA=no

[DHCPv4]
ClientIdentifier=mac
UseDomains=yes
EOF
  mkdir -p /etc/systemd/networkd.conf.d
  cat >/etc/systemd/networkd.conf.d/salvo.conf <<'EOF'
# Written by the Salvo image recipe. Addresses and routes that the Salvo agent
# and Tailscale set stay when the network service starts again.
[Network]
ManageForeignRoutes=no
ManageForeignRoutingPolicyRules=no
EOF
  systemctl enable systemd-networkd.service >/dev/null 2>&1 || true
  systemctl mask systemd-networkd-wait-online.service >/dev/null 2>&1 || true
  # A plain SSH service starts with the boot. The socket would start it only
  # at the first connection, which then waits.
  systemctl disable ssh.socket >/dev/null 2>&1 || true
  systemctl enable ssh.service >/dev/null 2>&1 || true
  # Things for real hardware, for a screen, or for a server that runs for
  # months.
  for unit in multipathd.service multipathd.socket ModemManager.service udisks2.service apport.service \
    grub-common.service ubuntu-fan.service lxd-installer.socket pollinate.service \
    networkd-dispatcher.service lvm2-monitor.service blk-availability.service open-vm-tools.service \
    vgauth.service e2scrub_reap.service e2scrub_all.timer motd-news.timer update-notifier-download.timer \
    update-notifier-motd.timer man-db.timer dpkg-db-backup.timer fwupd-refresh.timer ua-timer.timer \
    ubuntu-advantage.service secureboot-db.service console-setup.service keyboard-setup.service setvtrgb.service \
    plymouth-quit-wait.service rsyslog.service sysstat.service; do
    systemctl disable "$unit" >/dev/null 2>&1 || true
  done
  # The drivers of the system disk are inside the kernel, so the boot needs no
  # initial RAM disk. Ubuntu's boot loader has a mode for that. When such a
  # boot fails, it starts again with the RAM disk on its own. No output goes to
  # the serial port, which nobody sees and which is slow.
  part="$(findmnt -no PARTUUID / || true)"
  builtin=1
  for c in SCSI_VIRTIO VIRTIO_PCI BLK_DEV_SD EXT4_FS; do
    for k in /boot/config-*; do grep -q "^CONFIG_$c=y" "$k" || builtin=""; done
  done
  mkdir -p /etc/default/grub.d
  {
    echo "# Written by the Salvo image recipe."
    echo 'GRUB_CMDLINE_LINUX_DEFAULT="consoleblank=0 quiet loglevel=3 console=tty1"'
    if [ -n "$part" ] && [ -n "$builtin" ]; then echo "GRUB_FORCE_PARTUUID=$part"; fi
  } >/etc/default/grub.d/99-salvo.cfg
  update-grub >/dev/null 2>&1
  : >/etc/salvo/lean
fi

step "Cleaning up for the image"
rm -f "$EXTRA_SCRIPT"
apt-get clean
rm -rf /var/lib/apt/lists/* /tmp/* /var/tmp/*
# The SSH host keys of this build server must not get into the image. They
# cannot go now: sshd reads them again for each new connection, and the engine
# still needs one. So a small unit removes them when the server shuts down for
# the snapshot. On a new server, cloud-init or `salvo-agent prepare` makes new
# ones, and the agent then installs the key of the machine's volume. The keys
# that open the build server go the same way: a key that the user gives up
# later must not open the machines that start from this image.
cat >/etc/systemd/system/salvo-seal.service <<'EOF'
# Written by the Salvo image recipe.
[Unit]
Description=Salvo: remove the SSH keys of the build server at shutdown
ConditionPathExists=/etc/salvo/seal

[Service]
Type=oneshot
RemainAfterExit=yes
ExecStart=/bin/true
ExecStop=/bin/sh -c 'rm -f /root/.ssh/authorized_keys /home/*/.ssh/authorized_keys /etc/ssh/ssh_host_*_key /etc/ssh/ssh_host_*_key.pub /etc/salvo/seal /etc/systemd/system/multi-user.target.wants/salvo-seal.service'

[Install]
WantedBy=multi-user.target
EOF
: >/etc/salvo/seal
systemctl daemon-reload
systemctl enable --now salvo-seal.service >/dev/null 2>&1
# cloud-init must run again on each server that starts from the image.
if command -v cloud-init >/dev/null; then cloud-init clean --logs >/dev/null 2>&1 || true; fi
# On an image that boots without cloud-init, this comes after the line above:
# "clean" runs a script of the Ubuntu installer that deletes the switch.
if [ -e /etc/salvo/lean ]; then touch /etc/cloud/cloud-init.disabled; fi
# An empty machine ID makes systemd write a new one at the next boot.
truncate -s 0 /etc/machine-id
rm -f /var/lib/dbus/machine-id /var/lib/systemd/random-seed
# Logs and shell history of the build.
journalctl --rotate >/dev/null 2>&1 || true
journalctl --vacuum-time=1s >/dev/null 2>&1 || true
find /var/log -type f \( -name '*.gz' -o -name '*.[0-9]' -o -name '*.old' \) -delete 2>/dev/null || true
find /var/log -type f -not -path '/var/log/journal/*' -exec truncate -s 0 {} + 2>/dev/null || true
rm -f /root/.bash_history /root/.zsh_history /root/.lesshst /root/.wget-hsts
find /home -maxdepth 2 \( -name .bash_history -o -name .zsh_history \) -delete 2>/dev/null || true
# systemd rebuilds its caches at the first boot when these are older than /usr.
touch /etc/.updated /var/.updated
sync
# Blocks of deleted files would still be in the snapshot, and each start of a
# server copies it.
fstrim / >/dev/null 2>&1 || true

step "The image is ready"
