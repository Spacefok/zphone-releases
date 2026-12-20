const path=require('node:path');
const STARTUP_NAME='ZphoneTest';
const STARTUP_ARGS=[];
const samePath=(a,b)=>typeof a==='string'&&a.toLowerCase()===b.toLowerCase();

// Only recognize our old Run entry. Never execute the command stored in Windows.
function legacyLogin(item,executable){
  const args=item.args||[];
  // Electron on Windows can omit the switches and return only positional arguments.
  const prefix=args.slice(0,-1).join(' ');
  if(prefix!=='Hidden'&&prefix!=='-NoProfile -NonInteractive -WindowStyle Hidden -EncodedCommand')return false;
  const old=Buffer.from(args.at(-1),'base64').toString('utf16le');
  return samePath(old,"Start-Process -FilePath '"+executable.replaceAll("'","''")+"' -Verb RunAs -WindowStyle Hidden");
}

function createStartup({app,executable=process.execPath,storedPath,name=STARTUP_NAME,available=process.platform==='win32'&&app.isPackaged}){
  let previous=typeof storedPath==='string'&&storedPath?storedPath:executable;
  const shell=path.win32.join(process.env.SystemRoot||'C:\\Windows','System32','WindowsPowerShell','v1.0','powershell.exe');
  const read=()=>{
    if(!available)return {available:false,enabled:false};
    try{
      const find=(target,match)=>app.getLoginItemSettings({path:target,args:STARTUP_ARGS}).launchItems?.find(
        item=>item.name===name&&item.scope==='user'&&samePath(item.path,target)&&match(item));
      const direct=target=>find(target,item=>!item.args?.length);
      const current=direct(executable);
      const older=!current&&!samePath(previous,executable)&&direct(previous);
      const legacy=!current&&!older&&find(shell,item=>legacyLogin(item,executable)||legacyLogin(item,previous));
      const item=current||older||legacy;
      return {available:true,enabled:Boolean(item?.enabled),registered:Boolean(item),
        legacy:Boolean(legacy?.enabled),otherVersion:Boolean(older)};
    }catch{return {available:false,enabled:false};}
  };
  return {read,executable,set(enabled){
    if(typeof enabled!=='boolean')throw Error('Некорректная настройка автозапуска.');
    if(!available)throw Error('Автозапуск доступен только в Windows-сборке.');
    app.setLoginItemSettings({name,path:executable,args:STARTUP_ARGS,openAtLogin:enabled,enabled});
    const result=read();
    if(!result.available||result.enabled!==enabled||result.legacy||result.otherVersion||(!enabled&&result.registered))
      throw Error('Windows не подтвердила изменение автозапуска.');
    previous=executable;
    return result;
  }};
}

function shouldStartHidden(settings,trayAvailable){return settings.startInTray===true&&Boolean(trayAvailable);}
module.exports={createStartup,shouldStartHidden,STARTUP_NAME,STARTUP_ARGS};
