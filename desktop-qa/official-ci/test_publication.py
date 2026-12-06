"""Test the exact public file set, never private operator content."""
import json
from pathlib import Path
import re
import unittest
import yaml

ROOT=Path(__file__).resolve().parent
REPO=ROOT.parents[1]

class Publication(unittest.TestCase):
    def test_public_allowlist(self):
        paths=json.loads((ROOT/'publish-files.json').read_text())
        self.assertEqual(len(paths),len(set(paths)))
        forbidden=['C:'+'\\Users\\','C:'+'/Users/','/'+'srv/','/'+'home/']
        for relative in paths:
            p=REPO/relative
            self.assertTrue(p.is_file(),relative)
            text=p.read_text(encoding='utf-8')
            for needle in forbidden:self.assertNotIn(needle,text,relative)
            self.assertNotIn('-----BEGIN '+'PRIVATE KEY-----',text)
            if p.suffix=='.cs':
                self.assertNotRegex(text,r'Button\("[A-Za-z][A-Za-z0-9_-]{5,}"\)')
        self.assertNotIn('desktop-qa/official-ci/host.py',paths)
        self.assertNotIn('desktop-qa/official-ci/README.md',paths)
    def test_push_only_exact_branch(self):
        data=yaml.safe_load((REPO/'.github/workflows/official-windows-ui-qa.yml').read_text())
        triggers=data.get('on',data.get(True))
        self.assertEqual(triggers['push'],{'branches':['codex/official-windows-ui-qa']})
        self.assertEqual(set(triggers),{'push','workflow_dispatch'})
        self.assertIn("github.event_name == 'workflow_dispatch'",data['jobs']['signal']['if'])
        env=data['jobs']['windows']['env']
        self.assertIn("'preflight'",env['QA_STAGE'])
        self.assertIn("github.event_name == 'push'",env['QA_STAGE'])
        self.assertIn("'3.0.20'",env['QA_VERSION'])
        self.assertEqual(env['QA_RUN_ID'],'${{ github.run_id }}')
        for step in data['jobs']['windows']['steps']:
            condition=step.get('if','')
            self.assertNotIn('inputs.stage',condition)

if __name__=='__main__':unittest.main()
