#!/usr/bin/env python3
"""Build the current host's local-Web Baiz; no device or business task is started."""
import argparse,os,platform,shutil,subprocess,zipfile,tarfile
from pathlib import Path
ROOT=Path(__file__).resolve().parents[1]
def run(*args):subprocess.run([str(a) for a in args],cwd=ROOT,check=True)
def detect_version(explicit):
 if explicit:return explicit.strip()
 try:
  tag=subprocess.check_output(['git','describe','--tags','--exact-match','HEAD'],cwd=ROOT,stderr=subprocess.DEVNULL,text=True).strip()
  if tag:return tag
 except Exception:pass
 try:
  desc=subprocess.check_output(['git','describe','--tags','--always','--dirty'],cwd=ROOT,stderr=subprocess.DEVNULL,text=True).strip()
  if desc:return desc
 except Exception:pass
 return 'dev'
def main():
 p=argparse.ArgumentParser();p.add_argument('--package',action='store_true');p.add_argument('--skip-web',action='store_true');p.add_argument('--output',default='release');p.add_argument('--version',default='');args=p.parse_args()
 version=detect_version(args.version)
 run(os.environ.get('PYTHON',os.sys.executable),'android-capture/build.py','--check')
 system=platform.system();suffix='.exe' if system=='Windows' else ''
 if not args.skip_web:
  npm=shutil.which('npm.cmd' if system=='Windows' else 'npm')
  if not npm:raise SystemExit('npm is required only to build the frontend')
  if system=='Windows':run('cmd.exe','/d','/c',npm,'--prefix','web','run','build')
  else:run(npm,'--prefix','web','run','build')
 (ROOT/'bin').mkdir(exist_ok=True)
 run('go','build','-trimpath','-ldflags',f'-X baiz/internal/platform.AppVersion={version}','-o',ROOT/'bin'/('baiz'+suffix),'./cmd/baiz')
 if not args.package:return
 goos=subprocess.check_output(['go','env','GOOS'],cwd=ROOT,text=True).strip();arch=subprocess.check_output(['go','env','GOARCH'],cwd=ROOT,text=True).strip()
 folder=ROOT/args.output/f'baiz-{goos}-{arch}'
 if folder.exists():raise SystemExit('Release directory already exists; choose another --output')
 folder.mkdir(parents=True)
 shutil.copy2(ROOT/'bin'/('baiz'+suffix),folder/('baiz'+suffix));shutil.copytree(ROOT/'web/dist',folder/'web/dist')
 for document in ('README.md','README.en.md','LICENSE','NOTICE'):
  shutil.copy2(ROOT/document,folder/document)
 if (ROOT/'assets').is_dir(): shutil.copytree(ROOT/'assets',folder/'assets')
 shutil.copy2(ROOT/'launchers'/('start-baiz.bat' if system=='Windows' else 'start-baiz.command'),folder/('start-baiz.bat' if system=='Windows' else 'start-baiz.command'))
 # README logo/attributions remain usable offline. No user data or private key is copied.
 shutil.copytree(ROOT/'web/public/brand',folder/'web/public/brand');shutil.copytree(ROOT/'web/public/fonts',folder/'web/public/fonts')
 (folder/'android-capture').mkdir();shutil.copy2(ROOT/'android-capture/LICENSE',folder/'android-capture/LICENSE');shutil.copy2(ROOT/'android-capture/THIRD_PARTY.md',folder/'android-capture/THIRD_PARTY.md')
 if system=='Windows':
  with zipfile.ZipFile(str(folder)+'.zip','w',zipfile.ZIP_DEFLATED) as archive:
   for path in sorted(folder.rglob('*')):
    if path.is_file():archive.write(path,path.relative_to(folder.parent))
 else:
  with tarfile.open(str(folder)+'.tar.gz','w:gz') as archive:archive.add(folder,arcname=folder.name)
 print('Release:',folder)
if __name__=='__main__':main()
