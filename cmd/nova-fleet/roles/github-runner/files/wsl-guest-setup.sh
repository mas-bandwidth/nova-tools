#!/bin/sh
# wsl-guest-setup.sh NAME USER PORT KEYS: a WSL guest distro's own settings (tasks/wsl-guest.yml; cmd/nova-fleet/README.md,
# "A WSL guest distro"), run as root inside the guest by its host distro: wsl.exe -d NAME -u root --exec /bin/sh -s ...
# with this file on stdin. KEYS is the login's authorized public keys, base64 of the lines.
#
#   /etc/wsl.conf      exactly the file below: systemd, USER the default login, hostname NAME, interop off (no Windows
#                      program runs from here, wsl.exe -u root among them), no Windows PATH, no Windows drive mounted
#   USER, root         USER a login with a locked password and no sudo (the guest's row names root its admin login:
#                      README "The admin login"), and both with KEYS in their ~/.ssh/authorized_keys (added where
#                      missing, none taken away)
#   sshd               openssh-server, listening on PORT (/etc/ssh/sshd_config.d/10-nova-wsl-guest.conf), started by
#                      ssh.service at boot (ssh.socket off): WSL2 distros share one network, and 22 is the host's.
#                      Once openssh.yml has switched the guest to nova-sshd (enabled, /etc/ssh/sshd_not_to_be_run),
#                      the distro's units are left as that switch set them
#
#   packages           apt-get full-upgrade on every run, and unattended-upgrades installed and on (daily)
#
# One line: GUEST-SETUP NAME wslconf=ok|set user=ok|made keys=<n> upgraded=<n> autoupgrade=ok|set sshd=ok|set
# restart=owed|no. restart=owed: the
# guest runs on the old /etc/wsl.conf until wsl.exe --terminate NAME (the play does it).
set -eu
name=$1 user=$2 port=$3 keys=$4
case "$name" in *[!A-Za-z0-9._-]* | '') echo "GUEST-SETUP BAD-ARGS name=$name"; exit 2 ;; esac
case "$user" in *[!a-z0-9_-]* | '' | root) echo "GUEST-SETUP BAD-ARGS user=$user"; exit 2 ;; esac
case "$port" in *[!0-9]* | '' | 22) echo "GUEST-SETUP BAD-ARGS port=$port"; exit 2 ;; esac

restart=no
want=$(cat <<EOF
# nova-fleet (wsl-guest.yml): a WSL guest distro of this Windows, interop off. Changed here, it is put back.
[boot]
systemd=true

[user]
default=$user

[network]
hostname=$name

[interop]
enabled=false
appendWindowsPath=false

[automount]
enabled=false
mountFsTab=false
EOF
)
wslconf=ok
if [ "$(cat /etc/wsl.conf 2>/dev/null)" != "$want" ]; then
	printf '%s\n' "$want" >/etc/wsl.conf.nova-new
	chmod 0644 /etc/wsl.conf.nova-new
	mv /etc/wsl.conf.nova-new /etc/wsl.conf
	wslconf=set restart=owed
fi

made=ok
if ! id -u "$user" >/dev/null 2>&1; then
	useradd -m -s /bin/bash "$user"
	made=made
fi
passwd -l "$user" >/dev/null
for who in "$user" root; do
	home=$(getent passwd "$who" | cut -d: -f6)
	install -d -m 0700 -o "$who" -g "$who" "$home/.ssh"
	ak=$home/.ssh/authorized_keys
	touch "$ak"
	printf '%s' "$keys" | base64 -d | while IFS= read -r k; do
		[ -n "$k" ] || continue
		grep -qxF "$k" "$ak" || printf '%s\n' "$k" >>"$ak"
	done
	chown "$who:$who" "$ak"
	chmod 0600 "$ak"
done
n=$(grep -c . "$ak" || true)

# every package current now, and kept so by unattended-upgrades (security updates daily): a guest is a fresh image
export DEBIAN_FRONTEND=noninteractive
apt-get update -q >/dev/null
upgraded=$(apt-get -s full-upgrade | grep -c '^Inst ' || true)
if [ "$upgraded" -gt 0 ]; then apt-get -y -q -o Dpkg::Options::=--force-confold full-upgrade >/dev/null; fi
auto=ok
if ! dpkg-query -W -f='${Status}' unattended-upgrades 2>/dev/null | grep -q 'install ok installed'; then
	apt-get install -y -q unattended-upgrades >/dev/null
	auto=set
fi
wantauto='APT::Periodic::Update-Package-Lists "1";
APT::Periodic::Unattended-Upgrade "1";'
if [ "$(cat /etc/apt/apt.conf.d/20auto-upgrades 2>/dev/null)" != "$wantauto" ]; then
	printf '%s\n' "$wantauto" >/etc/apt/apt.conf.d/20auto-upgrades
	auto=set
fi

sshd=ok
if ! command -v sshd >/dev/null 2>&1 && [ ! -x /usr/sbin/sshd ]; then
	apt-get install -y -q openssh-server >/dev/null
	sshd=set
fi
conf=/etc/ssh/sshd_config.d/10-nova-wsl-guest.conf
wantconf="# nova-fleet (wsl-guest.yml): this guest's sshd port (WSL2 distros share one network; 22 is the host distro's)
Port $port"
if [ "$(cat "$conf" 2>/dev/null)" != "$wantconf" ]; then
	printf '%s\n' "$wantconf" >"$conf"
	sshd=set restart=owed
fi
/usr/sbin/sshd -t
# switched by openssh.yml: nova-sshd serves the port, the distro units are off and its sshd_not_to_be_run holds them
# so (its revert puts them back); left as they are
if [ -e /etc/ssh/sshd_not_to_be_run ] && systemctl is-enabled nova-sshd.service >/dev/null 2>&1; then
	:
elif systemctl is-enabled ssh.socket >/dev/null 2>&1 || ! systemctl is-enabled ssh.service >/dev/null 2>&1; then
	systemctl disable ssh.socket >/dev/null 2>&1 || true
	systemctl enable ssh.service >/dev/null 2>&1
	sshd=set restart=owed
fi
echo "GUEST-SETUP $name wslconf=$wslconf user=$made keys=$n upgraded=$upgraded autoupgrade=$auto sshd=$sshd restart=$restart"
