import os
from pathlib import Path
import shutil
import subprocess
import tempfile
import unittest

ROOT = Path(__file__).resolve().parents[2]


class RecordWalkthroughsTests(unittest.TestCase):
    def record(self, npx):
        """Runs the recorder without Docker; npx stands for Playwright."""
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        repo, tools = Path(tmp.name) / 'repo', Path(tmp.name) / 'bin'
        for name in ('scripts/record-walkthroughs.sh', 'demo/walkthroughs/run.sh'):
            (repo / name).parent.mkdir(parents=True)
            shutil.copy(ROOT / name, repo / name)
        tools.mkdir()
        for name, body in {'node': '', 'npm': '', 'npx': npx, 'ffmpeg': 'for out; do :; done; echo clip > "$out"'}.items():
            (tools / name).write_text(f'#!/bin/bash\n{body}\n')
            (tools / name).chmod(0o755)
        env = dict(os.environ, PATH=f"{tools}{os.pathsep}{os.environ['PATH']}")
        result = subprocess.run([repo / 'scripts/record-walkthroughs.sh', '01-login'], cwd=repo, env=env, capture_output=True, text=True)
        return result, sorted(p.name for p in (repo / 'server/docs/media').iterdir())

    def test_clips_of_a_run_without_docker_are_kept(self):
        # Playwright finds its configuration, and leaves its videos, where it is started.
        result, clips = self.record('d=output/videos/01-login-01-login-desktop; mkdir -p $d && touch $d/video.webm')
        self.assertEqual((result.returncode, clips), (0, ['01-login.webp']), result.stdout + result.stderr)

    def test_a_run_without_a_video_fails(self):
        result, clips = self.record('')
        self.assertEqual((result.returncode, clips), (1, []), result.stdout + result.stderr)


if __name__ == '__main__':
    unittest.main()
