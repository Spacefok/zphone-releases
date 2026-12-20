import test from 'node:test';
import assert from 'node:assert/strict';
import {createStartup,shouldStartHidden,STARTUP_ARGS,STARTUP_NAME} from '../desktop/startup.cjs';
import path from 'node:path';
function fixture(options={}){
  let entries=[],writes=[];
  const executable='C:\\Zphone Test\\Zphone-Test.exe';
  const app={isPackaged:true,getLoginItemSettings:({path})=>({launchItems:entries.filter(item=>item.path.toLowerCase()===path.toLowerCase())}),setLoginItemSettings:settings=>{
    writes.push(settings);entries=entries.filter(item=>item.name!==settings.name);if(settings.openAtLogin)entries.push({...settings,scope:'user'});
  }};
  const controller=createStartup({app,executable,available:true,...options});
  return {controller,writes,app,executable,setEntries:value=>{entries=value;}};
}
test('startup is opt-in and registering quotes via the native API, not a shell',()=>{
  const f=fixture();assert.equal(f.controller.read().enabled,false);assert.equal(f.writes.length,0);
  assert.equal(f.controller.set(true).enabled,true);assert.deepEqual(f.writes[0],{name:STARTUP_NAME,path:f.executable,args:STARTUP_ARGS,openAtLogin:true,enabled:true});
  assert.equal(f.controller.set(false).enabled,false);assert.equal(f.controller.read().registered,false);
});
test('startup ignores other registry entries and respects Task Manager disablement',()=>{
  const f=fixture();f.setEntries([{name:'OtherApp',path:f.executable,args:STARTUP_ARGS,scope:'user',enabled:true}]);assert.equal(f.controller.read().enabled,false);
  f.setEntries([{name:STARTUP_NAME,path:f.executable,args:STARTUP_ARGS,scope:'user',enabled:false}]);assert.equal(f.controller.read().registered,true);assert.equal(f.controller.read().enabled,false);assert.equal(f.writes.length,0);
});
test('a saved older portable path remains visible and explicit enable replaces it',()=>{
  const f=fixture({storedPath:'C:\\Previous\\Zphone-Test.exe'});f.setEntries([{name:STARTUP_NAME,path:'C:\\Previous\\Zphone-Test.exe',args:STARTUP_ARGS,scope:'user',enabled:true}]);
  assert.equal(f.controller.read().enabled,true);assert.equal(f.controller.read().otherVersion,true);assert.equal(f.controller.set(true).otherVersion,false);
});
test('unavailable or unsuccessful registration cannot be reported as enabled',()=>{
  const f=fixture({available:false});assert.equal(f.controller.read().available,false);assert.throws(()=>f.controller.set(true));assert.equal(f.writes.length,0);
  const g=fixture();g.app.setLoginItemSettings=()=>{};assert.throws(()=>g.controller.set(true),/не подтвердила/);assert.throws(()=>g.controller.set('true'),/Некорректная/);
});
test('start hidden is independent of login registration and needs a usable tray',()=>{
  assert.equal(shouldStartHidden({},true),false);assert.equal(shouldStartHidden({startInTray:true},true),true);
  assert.equal(shouldStartHidden({startInTray:true,startWithWindows:false},true),true);
  assert.equal(shouldStartHidden({startInTray:false,startWithWindows:true},true),false);
  assert.equal(shouldStartHidden({startInTray:true},false),false);assert.equal(shouldStartHidden({startInTray:'true'},true),false);
});
function legacy(executable,enabled=true){
  const script="Start-Process -FilePath '"+executable.replaceAll("'","''")+"' -Verb RunAs -WindowStyle Hidden";
  return {name:STARTUP_NAME,scope:'user',enabled,
    path:path.win32.join(process.env.SystemRoot||'C:\\Windows','System32','WindowsPowerShell','v1.0','powershell.exe'),
    args:['Hidden',Buffer.from(script,'utf16le').toString('base64')]};
}
test('legacy login is recognized with positional or complete args and replaced by a direct launch',()=>{
  for(const full of [true,false]){
    const f=fixture({executable:"C:\\User's files\\Zphone-Preview.exe"});
    const item=legacy("C:\\User's files\\Zphone-Preview.exe");
    if(full)item.args=['-NoProfile','-NonInteractive','-WindowStyle','Hidden','-EncodedCommand',item.args[1]];
    f.setEntries([item]);assert.equal(f.controller.read().legacy,true);assert.equal(f.writes.length,0);
    assert.equal(f.controller.set(true).legacy,false);
    assert.equal(f.writes[0].path,f.controller.executable);
    assert.deepEqual(f.writes[0].args,[]);
  }
});
test('migration only applies to an exact, enabled user entry and checks replacement',()=>{
  const f=fixture(),old=legacy(f.executable);
  for(const item of [{...old,enabled:false},{...old,name:'OtherApp'},{...old,scope:'machine'},legacy('C:\\Unrelated.exe')]){
    f.setEntries([item]);assert.equal(f.controller.read().legacy,false);
  }
  f.setEntries([old]);f.app.setLoginItemSettings=()=>{};
  assert.throws(()=>f.controller.set(true),/не подтвердила/);
});
test('a current direct login wins over a stale stored path',()=>{
  const f=fixture({storedPath:'C:\\Old\\App.exe'});
  f.setEntries([{name:STARTUP_NAME,scope:'user',enabled:true,path:f.executable,args:[]}]);
  assert.equal(f.controller.read().enabled,true);assert.equal(f.controller.read().otherVersion,false);
});
