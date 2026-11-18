"""Run with: uv run --with paramiko python deploy/deploy.py (from project root)."""
from pathlib import Path
import re
import sys
import paramiko

sys.stdout.reconfigure(encoding="utf-8", errors="replace")
ROOT = Path(__file__).resolve().parent.parent
access = dict(line.split("=", 1) for line in (ROOT / "server-access.local.txt").read_text().splitlines() if "=" in line)
client = paramiko.SSHClient()
client.load_system_host_keys()
client.set_missing_host_key_policy(paramiko.AutoAddPolicy())
client.connect(access["HOST"], username=access.get("USER", "root"), password=access["PASSWORD"], timeout=20, look_for_keys=False, allow_agent=False)

def run(command):
    _, stdout, stderr = client.exec_command(command, timeout=60)
    output = stdout.read().decode(errors="replace") + stderr.read().decode(errors="replace")
    output = re.sub(r"\d{6,}:[A-Za-z0-9_-]{20,}", "[REDACTED_TOKEN]", output)
    print(output.replace(access["PASSWORD"], "[REDACTED]"), end="")
    if stdout.channel.recv_exit_status():
        raise RuntimeError("Remote command failed")

try:
    run("set -eu; test ! -e /opt/yt-to-podcast-bot; id yt-podcast >/dev/null 2>&1 || useradd --system --home-dir /var/lib/yt-to-podcast-bot --create-home --shell /usr/sbin/nologin yt-podcast; install -d -m 755 /opt/yt-to-podcast-bot/bin /opt/yt-to-podcast-bot/tools/yt-dlp/linux")
    with client.open_sftp() as sftp:
        for local, remote, mode in [
            ("bin/yt-to-podcast-bot-linux-amd64", "/opt/yt-to-podcast-bot/bin/yt-to-podcast-bot", 0o755),
            ("tools/yt-dlp/linux/yt-dlp", "/opt/yt-to-podcast-bot/tools/yt-dlp/linux/yt-dlp", 0o755),
            (".env", "/opt/yt-to-podcast-bot/.env", 0o600),
            ("deploy/yt-to-podcast-bot.service", "/etc/systemd/system/yt-to-podcast-bot.service", 0o644),
        ]:
            sftp.put(str(ROOT / local), remote)
            sftp.chmod(remote, mode)
            print("Uploaded", local)
    run("set -eu; chown root:yt-podcast /opt/yt-to-podcast-bot/.env; chmod 640 /opt/yt-to-podcast-bot/.env; systemd-analyze verify /etc/systemd/system/yt-to-podcast-bot.service; systemctl daemon-reload; systemctl enable --now yt-to-podcast-bot.service; systemctl show yt-to-podcast-bot.service -p ActiveState -p SubState -p MainPID; journalctl -u yt-to-podcast-bot.service -n 10 --no-pager")
finally:
    client.close()
