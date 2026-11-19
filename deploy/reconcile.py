#!/usr/bin/python3
"""Single entry point for boot, timer, webhook, and manual deployment."""
import fcntl
import json
import os
from pathlib import Path
import subprocess


def run(*args, **kwargs):
    subprocess.run(args, check=True, **kwargs)


def main():
    if 'INVOCATION_ID' not in os.environ:
        os.execvp('systemctl', ['systemctl', 'start', 'deployment-reconcile.service'])
    state = Path('/var/lib/deployment-reconciler')
    state.mkdir(parents=True, exist_ok=True)
    with (state / 'lock').open('w') as lock:
        fcntl.flock(lock, fcntl.LOCK_EX)
        pending, processing = state / 'pending', state / 'processing'
        # Always reconcile once, including recovery after an interrupted run.
        while True:
            if pending.exists():
                pending.replace(processing)
            try:
                repositories = json.loads(Path('/etc/deployment-repositories.json').read_text())
                root = Path('/var/lib/deployment-repositories')
                root.mkdir(parents=True, exist_ok=True)
                # Fetch every input before applying any repository.
                for repository in repositories:
                    checkout = root / repository['name']
                    if not checkout.exists():
                        run('git', 'init', str(checkout))
                    run('git', '-C', str(checkout), 'fetch', '--depth=1', repository['url'], repository['branch'])
                    run('git', '-C', str(checkout), 'checkout', '--detach', '--force', 'FETCH_HEAD')
                environment = dict(os.environ, PYTHONPATH=str(root / 'host-services' / 'deploy'))
                for repository in repositories:
                    run('/usr/bin/python3', str(root / repository['name'] / 'deploy' / 'apply.py'), env=environment)
            except Exception:
                if processing.exists():
                    processing.replace(state / 'failed')
                raise
            processing.unlink(missing_ok=True)
            (state / 'failed').unlink(missing_ok=True)
            if not pending.exists():
                break


if __name__ == '__main__':
    main()
