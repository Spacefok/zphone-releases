import {execFile} from 'node:child_process';
import {promisify} from 'node:util';
import ipaddr from 'ipaddr.js';
import {normalizeNetwork} from '../shared/split-tunnel.mjs';
const run=promisify(execFile);

export async function reportNetworkType(){
  const script=`$a=@(Get-NetAdapter -Physical | Where-Object Status -eq 'Up');$types=@($a|ForEach-Object {if($_.NdisPhysicalMedium -eq 9){'wifi'}elseif($_.NdisPhysicalMedium -eq 14){'ethernet'}else{'other'}});$type=if($types -contains 'wifi'){'wifi'}elseif($types -contains 'ethernet'){'ethernet'}elseif($types.Count){'other'}else{'none'};@{networkType=$type}|ConvertTo-Json -Compress`;
  const result=await run('powershell.exe',['-NoProfile','-NonInteractive','-Command',script],{windowsHide:true,timeout:4500,maxBuffer:4096});
  const data=JSON.parse(result.stdout);return {networkType:['wifi','ethernet','other','none'].includes(data.networkType)?data.networkType:'unknown'};
}

export function conflictingAdapters({adapters,routedInterfaces}) {
  if(!Array.isArray(adapters)||!Array.isArray(routedInterfaces)||!routedInterfaces.length)throw Error('Cannot verify the current network route');
  return adapters.filter(adapter=>{
    if(adapter.Status!=='Up')return false;
    const description=adapter.InterfaceDescription||'',name=adapter.Name||'';
    if(!/Amnezia|WireGuard|Wintun|OpenVPN|\b(?:TAP|VPN|TUN|Tunnel)\b/i.test(description+' '+name))return false;
    // Radmin is an auxiliary LAN unless Windows selects it for Internet traffic.
    if(description==='Famatech Radmin VPN Ethernet Adapter'&&!routedInterfaces.includes(adapter.ifIndex))return false;
    return true;
  });
}

// Do not accept default routes, split defaults or arbitrary public routes from another tunnel.
// Only retain its existing private networks and explicitly approved public prefixes.
export function workNetwork(state,split={}){
  const conflicts=conflictingAdapters(state),workRoutes=new Set();
  if(!split.compatibility)return {conflicts,workRoutes:[]};
  const blocked=conflicts.filter(adapter=>{
    if(adapter.Name==='ZphoneTest'||state.routedInterfaces.includes(adapter.ifIndex)||!Array.isArray(state.routes))return true;
    const routes=state.routes.filter(r=>r.InterfaceIndex===adapter.ifIndex);
    if(!routes.length)return true;
    const approved=[];
    for(const route of routes){
      let cidr;
      try{cidr=normalizeNetwork(route.DestinationPrefix);}catch{return true;}
      const [address,bits]=ipaddr.parseCIDR(cidr);
      const within=prefix=>{
        const [net,width]=ipaddr.parseCIDR(prefix);
        return net.kind()===address.kind()&&bits>=width&&address.match(net,width);
      };
      if(['127.0.0.0/8','169.254.0.0/16','224.0.0.0/4','255.255.255.255/32','fe80::/10','ff00::/8','::1/128'].some(within))continue;
      if(!['10.0.0.0/8','172.16.0.0/12','192.168.0.0/16','fc00::/7'].some(within)&&
          (bits<8||!split.networks?.includes(cidr)))return true;
      approved.push(cidr);
    }
    if(!approved.length||workRoutes.size+approved.length>128)return true;
    for(const cidr of approved)workRoutes.add(cidr);
    return false;
  });
  return {conflicts:blocked,workRoutes:[...workRoutes]};
}

export async function windowsNetworkStatus(split={}) {
  const script=`$ErrorActionPreference='Stop'
$a=@(Get-NetAdapter -IncludeHidden | Select-Object Name,InterfaceDescription,Status,ifIndex)
$v4=@(Find-NetRoute -RemoteIPAddress 1.1.1.1 | Select-Object -ExpandProperty InterfaceIndex)
$v6=@(Find-NetRoute -RemoteIPAddress 2001:4860:4860::8888 -ErrorAction SilentlyContinue | Select-Object -ExpandProperty InterfaceIndex)
$admin=([Security.Principal.WindowsPrincipal][Security.Principal.WindowsIdentity]::GetCurrent()).IsInRole([Security.Principal.WindowsBuiltInRole]::Administrator)
$routes=@(${split.compatibility?'Get-NetRoute -PolicyStore ActiveStore | Select-Object InterfaceIndex,DestinationPrefix':''})
@{adapters=$a;routedInterfaces=@(($v4+$v6)|Select-Object -Unique);admin=$admin;routes=$routes}|ConvertTo-Json -Compress -Depth 4`;
  const result=await run('powershell.exe',['-NoProfile','-NonInteractive','-Command',script],{windowsHide:true,timeout:15000});
  const state=JSON.parse(result.stdout);
  return {...state,...workNetwork(state,split)};
}

export async function windowsNetworkDiagnostics() {
  const script=`$ErrorActionPreference='Stop'
$adapters=@(Get-NetAdapter -IncludeHidden | Where-Object {$_.Status -eq 'Up' -or $_.Name -eq 'ZphoneTest'} | Select-Object Name,InterfaceDescription,Status,ifIndex)
$interfaces=@(Get-NetIPInterface | Where-Object {$_.ConnectionState -eq 'Connected'} | Select-Object InterfaceAlias,InterfaceIndex,AddressFamily,NlMtu,InterfaceMetric)
$dns=@(Get-DnsClientServerAddress | Where-Object {$_.ServerAddresses.Count -gt 0} | Select-Object InterfaceAlias,InterfaceIndex,AddressFamily,ServerAddresses)
$v4=@(Find-NetRoute -RemoteIPAddress 1.1.1.1 -ErrorAction SilentlyContinue | Where-Object {$_.DestinationPrefix} | Select-Object InterfaceAlias,InterfaceIndex,DestinationPrefix,NextHop,RouteMetric)
$v6=@(Find-NetRoute -RemoteIPAddress 2001:4860:4860::8888 -ErrorAction SilentlyContinue | Where-Object {$_.DestinationPrefix} | Select-Object InterfaceAlias,InterfaceIndex,DestinationPrefix,NextHop,RouteMetric)
$counters=@(Get-NetAdapterStatistics -Name ZphoneTest -ErrorAction SilentlyContinue | Select-Object Name,ReceivedBytes,SentBytes,ReceivedDiscardedPackets,OutboundDiscardedPackets,ReceivedPacketErrors,OutboundPacketErrors)
@{adapters=$adapters;interfaces=$interfaces;dns=$dns;ipv4Route=$v4;ipv6Route=$v6;tunCounters=$counters}|ConvertTo-Json -Compress -Depth 5`;
  const result=await run('powershell.exe',['-NoProfile','-NonInteractive','-Command',script],{windowsHide:true,timeout:15000});
  return JSON.parse(result.stdout);
}
