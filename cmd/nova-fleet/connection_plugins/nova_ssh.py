# nova_ssh: ansible's own ssh connection, with one change: a task that becomes another user logs in as the machine's
# admin login (nova_admin_login, from its record's admin field) instead of the record's login, so the login itself
# needs no sudo. A task that runs as the login, without become, logs in as the login exactly as before: its home, its
# systemd --user, its facts. With become to root it logs in as the admin login and, when that is root, runs with no
# sudo at all; with become to another user (ghrunner, a trial user) it logs in as the admin login and sudo -u's to it;
# with become to the login itself it stays the login and drops the sudo. A machine with no admin login, or a become
# method other than sudo, is plain ssh. cmd/nova-fleet/README.md, "The admin login".
from __future__ import annotations

import re

import yaml

from ansible.errors import AnsibleError
from ansible.plugins.connection.ssh import DOCUMENTATION as _SSH_DOCUMENTATION
from ansible.plugins.connection.ssh import Connection as _SSHConnection

# ssh's own options (read from its documentation, so every one it has stays), renamed, plus admin_login: an option
# rather than a variable read here, so a delegated task takes the delegate's value
_doc = yaml.safe_load(_SSH_DOCUMENTATION)
_doc["name"] = "nova_ssh"
_doc["short_description"] = "ssh, logging a step that becomes another user in as the machine's admin login"
_doc["options"]["admin_login"] = {
    "description": ["The login a task that becomes another user logs in as (the machine row's admin); empty is plain ssh."],
    "type": "string",
    "default": "",
    "vars": [{"name": "nova_admin_login"}],
}
DOCUMENTATION = yaml.safe_dump(_doc, sort_keys=False)

_LOGIN = re.compile(r"^[a-z_][a-z0-9_-]{0,31}$")


class Connection(_SSHConnection):
    """ssh, logging in as the admin login for a task that becomes another user"""

    def update_vars(self, variables):
        super().update_vars(variables)
        admin = self.get_option("admin_login") or ""
        if not admin or self.become is None or self.become.name.rsplit(".", 1)[-1] != "sudo":
            return
        if not isinstance(admin, str) or not _LOGIN.match(admin):
            raise AnsibleError("nova_ssh: nova_admin_login %r is not a login name" % (admin,))
        login = self.get_option("remote_user")
        self._nova_login = login
        target = self.become.get_option("become_user") or "root"
        if target == login:
            self.become = None  # the login itself: no sudo, as the login
            return
        self.set_option("remote_user", admin)
        self.user = admin
        if target == admin:
            self.become = None  # the admin login is the target (root): no sudo

    def reset(self):
        # meta: reset_connection stops the shared connection of every login this machine is reached as, the admin
        # login's too, so a task after it (an async_status after a tailscale restart) never waits on a dead one
        current = self.get_option("remote_user")
        users = [current]
        for u in (getattr(self, "_nova_login", None), self.get_option("admin_login") or None):
            if u and u not in users:
                users.append(u)
        try:
            for u in users:
                self.set_option("remote_user", u)
                self.user = u
                super().reset()
        finally:
            self.set_option("remote_user", current)
            self.user = current
