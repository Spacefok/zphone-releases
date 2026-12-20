import {build,Platform} from 'electron-builder';
import {createRequire} from 'node:module';
import {execFileSync} from 'node:child_process';
import fs from 'node:fs/promises';
import path from 'node:path';
const require=createRequire(import.meta.url);
const config=require('../electron-builder.cjs');
const host=path.resolve('release/service/zphone-service.exe');
await fs.mkdir(path.dirname(host),{recursive:true});
for(const file of ['beeeps','mihomo','naive'])await fs.access('runtime/windows/'+file+'.exe');
const go=(...args)=>execFileSync('go',args,{cwd:'native/winservice',stdio:'inherit',
  env:{...process.env,GOOS:'windows',GOARCH:'amd64',CGO_ENABLED:'0',GOWORK:'off'}});
go('mod','verify');
go('test','-count=1','./...');
go('build','-trimpath','-buildvcs=false','-ldflags','-s -w','-o',host,'.');
await build({targets:Platform.WINDOWS.createTarget(['nsis']),publish:'never',config:{
  ...config,extraMetadata:{zphoneService:true},
  extraResources:[...config.extraResources,{from:host,to:'runtime/zphone-service.exe'}],
  nsis:{...config.nsis,perMachine:true,allowToChangeInstallationDirectory:false,runAfterFinish:false,include:'build/service.nsh'},
}});
