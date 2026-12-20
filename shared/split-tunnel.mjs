import ipaddr from 'ipaddr.js';

export function normalizeDomain(input){
  const invalid=()=>{throw Error('Введите домен без протокола, порта и пути.');};
  if(typeof input!=='string'||input.length>256)invalid();
  const raw=input.trim().replace(/\.$/,'');
  const suffix=raw.startsWith('*.'),name=suffix?raw.slice(2):raw;
  if(!/^[\p{L}\p{M}\d.-]+$/u.test(name))invalid();
  let host;
  try{host=new URL('https://'+name).hostname;}catch{invalid();}
  const labels=host.split('.');
  if(host.length>253||labels.length<2||ipaddr.isValid(host)||
     !labels.every(part=>/^[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?$/i.test(part)))invalid();
  return (suffix?'*.':'')+host;
}

export function normalizeNetwork(input){
  const invalid=()=>{throw Error('Введите IPv4, IPv6 или сеть с длиной префикса, например 10.20.0.0/16.');};
  if(typeof input!=='string'||input.length>64)invalid();
  const raw=input.trim();
  if(!/^[a-f0-9:.]+(?:\/[1-9]\d{0,2})?$/i.test(raw))invalid();
  const [addr,prefix]=raw.split('/'),v6=addr.includes(':');
  if(v6?!ipaddr.IPv6.isValid(addr):!ipaddr.IPv4.isValidFourPartDecimal(addr))invalid();
  const bits=v6?128:32,width=prefix?Number(prefix):bits;
  const ip=ipaddr.parse(addr);
  if(width>bits||(v6&&ip.isIPv4MappedAddress()))invalid();
  const cidr=ip.toString()+'/'+width;
  const start=(v6?ipaddr.IPv6:ipaddr.IPv4).networkAddressFromCIDR(cidr).toString();
  if(start!==ip.toString())throw Error('Нужен адрес начала сети: '+start+'/'+width);
  return cidr;
}

function uniqueRules(list,normalize,max){
  if(!Array.isArray(list)||list.length>max)throw Error('Допустимо не более '+max+' исключений.');
  return [...new Set(list.map(normalize))];
}

export function validateSplit(value={mode:'all',apps:[]},platform='windows') {
  if(!value||!['all','exclude','include'].includes(value.mode)||!Array.isArray(value.apps)||value.apps.length>200)throw Error('Некорректные настройки приложений.');
  const apps=[],seen=new Set();
  for(const item of value.apps){
    if(!item||typeof item.id!=='string'||typeof item.name!=='string'||!item.name.length||item.name.length>150)throw Error('Некорректное приложение.');
    const id=item.id;
    const valid=platform==='android'?/^[A-Za-z][\w]*(?:\.[\w]+)+$/.test(id)&&!['org.zphone.pilot','org.zphone.preview'].includes(id):/^[A-Za-z]:\\.+\.exe$/i.test(id)&&id.length<=1024&&!/[\x00-\x1f,<>"|?*]/.test(id)&&!/(?:^|\\)\.\.(?:\\|$)/.test(id);
    if(!valid)throw Error('Нужен полный путь к .exe или допустимое имя пакета.');
    const key=platform==='windows'?id.toLowerCase():id;
    if(!seen.has(key)){seen.add(key);apps.push({id,name:item.name});}
  }
  const result={mode:value.mode,apps};
  if(platform==='windows'){
    const domains=uniqueRules(value.domains===undefined?[]:value.domains,normalizeDomain,200);
    const networks=uniqueRules(value.networks===undefined?[]:value.networks,normalizeNetwork,64);
    if(value.compatibility!==undefined&&typeof value.compatibility!=='boolean')throw Error('Некорректный режим совместимости.');
    if(domains.length)result.domains=domains;
    if(networks.length)result.networks=networks;
    if(value.compatibility)result.compatibility=true;
  }
  return result;
}

export function splitRules(value,{vpn=false,udp=true,ipv6=true}={}) {
  const split=validateSplit(value);
  const rules=[];
  if(vpn){
    for(const domain of split.domains||[])rules.push(domain.startsWith('*.')
      ?'DOMAIN-SUFFIX,'+domain.slice(2)+',DIRECT':'DOMAIN,'+domain+',DIRECT');
    for(const network of split.networks||[])rules.push((network.includes(':')?'IP-CIDR6,':'IP-CIDR,')+network+',DIRECT,no-resolve');
  }
  if(vpn&&split.mode!=='all'){
    if(split.mode==='include'&&!split.apps.length)throw Error('Выберите хотя бы одно приложение для VPN.');
    for(const app of split.apps){
      if(split.mode==='include'&&!ipv6)rules.push(`AND,((PROCESS-PATH,${app.id}),(IP-CIDR6,::/0,no-resolve)),REJECT`);
      rules.push(`PROCESS-PATH,${app.id},${split.mode==='exclude'?'DIRECT':'Zphone-Test'}`);
      // Unsupported UDP must not fall through to the DIRECT catch-all.
      if(split.mode==='include'&&!udp)rules.push(`PROCESS-PATH,${app.id},REJECT`);
    }
    if(split.mode==='include')return [...rules,'PROCESS-PATH-REGEX,^$,REJECT','MATCH,DIRECT'];
  }
  if(!ipv6)rules.push('IP-CIDR6,::/0,REJECT,no-resolve');
  if(!udp)rules.push('NETWORK,udp,REJECT');
  return [...rules,'MATCH,Zphone-Test'];
}
