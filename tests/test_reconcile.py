import importlib.util
import json
import os
from pathlib import Path
import subprocess
import tempfile
import unittest
from unittest.mock import patch

spec = importlib.util.spec_from_file_location('reconcile', Path(__file__).parents[1] / 'deploy/reconcile.py')
reconcile = importlib.util.module_from_spec(spec)
spec.loader.exec_module(reconcile)


class ReconcileTest(unittest.TestCase):
    def setUp(self):
        self.temporary = tempfile.TemporaryDirectory()
        self.addCleanup(self.temporary.cleanup)
        self.root = Path(self.temporary.name)
        self.state = self.root / 'state'
        self.state.mkdir()
        self.config = self.root / 'config.json'
        self.config.write_text(json.dumps([
            dict(name=name, url='https://example/' + name, branch='master')
            for name in ['host-services', 'app']
        ]))
        original_path = Path
        def paths(value):
            return {
                '/var/lib/deployment-reconciler': self.state,
                '/var/lib/deployment-repositories': self.root / 'repositories',
                '/etc/deployment-repositories.json': self.config,
            }.get(value, original_path(value))
        self.enterContext(patch.object(reconcile, 'Path', side_effect=paths))
        self.enterContext(patch.dict(os.environ, INVOCATION_ID='test'))

    def test_fetches_all_repos_before_apply_and_drains_arriving_webhook(self):
        calls = []
        def run(*args, **kwargs):
            calls.append(args)
            if args[0] == '/usr/bin/python3' and len([call for call in calls if call[0] == '/usr/bin/python3']) == 1:
                (self.state / 'pending').touch()
        with patch.object(reconcile, 'run', side_effect=run):
            reconcile.main()
        applies = [call for call in calls if call[0] == '/usr/bin/python3']
        self.assertEqual(len(applies), 4)
        first_apply = next(index for index, call in enumerate(calls) if call[0] == '/usr/bin/python3')
        self.assertEqual(len([call for call in calls[:first_apply] if 'fetch' in call]), 2)
        self.assertFalse((self.state / 'pending').exists())
        self.assertFalse((self.state / 'processing').exists())

    def test_failure_records_marker_and_next_invocation_recovers(self):
        (self.state / 'pending').touch()
        with patch.object(reconcile, 'run', side_effect=subprocess.CalledProcessError(1, 'git')):
            with self.assertRaises(subprocess.CalledProcessError):
                reconcile.main()
        self.assertTrue((self.state / 'failed').exists())
        with patch.object(reconcile, 'run'):
            reconcile.main()
        self.assertFalse((self.state / 'failed').exists())

    def test_direct_invocation_redirects_to_bounded_service(self):
        with patch.dict(os.environ, {}, clear=True), patch.object(reconcile.os, 'execvp', side_effect=SystemExit) as execute:
            with self.assertRaises(SystemExit):
                reconcile.main()
        execute.assert_called_once_with('systemctl', ['systemctl', 'start', 'deployment-reconcile.service'])


if __name__ == '__main__':
    unittest.main()
