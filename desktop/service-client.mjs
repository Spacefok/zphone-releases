import {spawn} from 'node:child_process';
import {createInterface} from 'node:readline';

export function serviceOptions(config){
  if(config.tun?.enable!==true||config.proxies?.length!==1)throw Error('Expected VPN configuration');
  return {
    port:config['mixed-port'],proxy:config.proxies[0],rules:config.rules,
    exclude:config.tun['route-exclude-address']||[],
    split:config['find-process-mode']==='strict',sniff:Boolean(config.sniffer),
    pinDNS:config.dns.nameserver[0].endsWith('#Zphone-Test'),ipv6:config.dns.ipv6,
  };
}

export function startServiceClient(binary,config,launch=spawn){
  const child=launch(binary,['--client'],{windowsHide:true,stdio:['pipe','pipe','ignore']});
  const pending=new Map();
  let next=0,closed=false;
  const close=()=>{
    closed=true;
    for(const entry of pending.values())entry.finish(false);
  };
  child.on('error',close);
  child.once('exit',close);
  child.stdin.on('error',close);
  child.stdout.on('error',close);
  const lines=createInterface({input:child.stdout});
  lines.on('error',close);
  lines.on('line',line=>{
    try{
      const {id,ok,data}=JSON.parse(line);
      pending.get(id)?.finish(ok===true,data);
    }catch{close();child.kill();}
  });
  child.stdin.write(JSON.stringify(serviceOptions(config))+'\n');
  return {
    child,
    request(route,timeout){
      return new Promise((resolve,reject)=>{
        if(closed||pending.size>=16)return reject(Error('VPN service unavailable'));
        const id=++next;
        const timer=setTimeout(()=>finish(false),timeout);
        function finish(ok,data){
          clearTimeout(timer);
          pending.delete(id);
          if(ok)resolve(data);else reject(Error('VPN service request failed'));
        }
        pending.set(id,{finish});
        child.stdin.write(JSON.stringify({id,route})+'\n');
      });
    },
    stop(){
      close();
      if(child.stdin.writable)child.stdin.write('{"stop":true}\n');
    },
  };
}
