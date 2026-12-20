const path=require('node:path');
const fs=require('node:fs/promises');
const {randomUUID}=require('node:crypto');
const {execFile}=require('node:child_process');
const {promisify}=require('node:util');
const {setTimeout:sleep}=require('node:timers/promises');

const flag='--zphone-vpn-request=';
const ticket=(app,id)=>path.join(app.getPath('userData'),'.vpn-request-'+id);

// Only the explicit Connect action can hand over a pending VPN request.
// No profile data or command supplied by the renderer crosses the UAC boundary.
async function requestVpnConsent(app,run=promisify(execFile)){
  const id=randomUUID();
  const powershell=path.win32.join(process.env.SystemRoot,'System32','WindowsPowerShell','v1.0','powershell.exe');
  try{
    await run(powershell,['-NoProfile','-NonInteractive','-Command',
      "Start-Process -ErrorAction Stop -FilePath $env:ZPHONE_CURRENT_EXE -Verb RunAs -ArgumentList '"+flag+id+"'"],
      {windowsHide:true,env:{...process.env,ZPHONE_CURRENT_EXE:process.execPath}});
  }catch{
    throw Error('Windows не подтвердила запуск VPN. Подключение отменено.');
  }
  app.once('will-quit',()=>{
    app.releaseSingleInstanceLock();
    // Signal only after shutdown of the old engine and the settings queue.
    try{require('node:fs').mkdirSync(ticket(app,id));}catch{/* The new window will open disconnected. */}
  });
  app.quit();
}

async function consumeVpnRequest(app,argv,attempts=150){
  const id=argv.find(value=>value.startsWith(flag))?.slice(flag.length);
  if(!id||!/^[a-f0-9]{8}(?:-[a-f0-9]{4}){3}-[a-f0-9]{12}$/.test(id))return false;
  const dir=ticket(app,id);
  for(let n=0;n<attempts;n++){
    try{
      const info=await fs.lstat(dir);
      if(!info.isDirectory()||info.isSymbolicLink())return false;
      await fs.rmdir(dir);
      return Math.abs(Date.now()-info.mtimeMs)<30000;
    }catch(error){
      if(error.code!=='ENOENT')return false;
      await sleep(100);
    }
  }
  return false;
}

module.exports={requestVpnConsent,consumeVpnRequest};
