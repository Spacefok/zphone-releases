import test from 'node:test';
import assert from 'node:assert/strict';
import {validateSplit,normalizeNetwork,normalizeDomain} from '../shared/split-tunnel.mjs';
import {coreConfig} from '../shared/profiles.mjs';
import {decodeSettings} from '../desktop/settings-store.mjs';
import {workNetwork} from '../desktop/windows-network.mjs';

const app={name:'Git Proxy',id:'C:\\Apps\\gitproxy.exe'};
const split={mode:'exclude',apps:[app],domains:['GIT.Example.org.','git.example.org','*.dev.example.org'],
  networks:['192.0.2.3','192.0.2.3/32','10.20.0.0/16','2001:0db8::/48','2001:db8::1'],compatibility:true};
const profile={protocol:'NaiveProxy',server:'192.0.2.1',port:443,username:'qa',password:'fake-password',sni:'qa.invalid'};
const opts={mode:'vpn',split,port:20345,apiPort:20346,naivePort:20347,secret:'v'.repeat(20),workRoutes:['10.22.0.0/16']};
test('address exceptions survive a settings round trip without replacing existing app selections',()=>{
  const saved=decodeSettings(JSON.stringify({split}),{});
  assert.deepEqual(saved.split,{...split,domains:['git.example.org','*.dev.example.org'],
    networks:['192.0.2.3/32','10.20.0.0/16','2001:db8::/48','2001:db8::1/128']});
  assert.deepEqual(decodeSettings(JSON.stringify(saved),{}),saved);
  assert.deepEqual(validateSplit({mode:'all',apps:[],domains:[],networks:[],compatibility:false}),{mode:'all',apps:[]});
  assert.equal(normalizeDomain('пример.рф'),'xn--e1afmkfd.xn--p1ai');
});
test('reject invalid addresses, injected core rules, implicit expansion and invalid settings',()=>{
  for(const name of ['*.org','*','git..com','git,REJECT','https://git.example.com','a.test:80','git.test/path','1.2.3.4','-a.b','a.b\nMATCH,DIRECT',null])
    assert.throws(()=>normalizeDomain(name),String(name));
  for(const address of ['1.2.3','010.0.0.1','0.0.0.0/0','::/0','1.2.3.4/33','1.2.3.4/24','::/129','::ffff:10.0.0.1','1.2.3.4,REJECT','fe80::a%2','::/01',null])
    assert.throws(()=>normalizeNetwork(address),String(address));
  for(const extra of [{compatibility:'false'},{networks:{}},{domains:null},{domains:Array(201).fill('git.test')}])
    assert.throws(()=>validateSplit({...split,...extra}));
});
test('network exceptions preserve Naive endpoint, unsupported protocol guards and protected DNS',()=>{
  const c=coreConfig(profile,opts);
  assert.deepEqual(c.tun['route-exclude-address'],['192.0.2.1/32',...validateSplit(split).networks,'10.22.0.0/16']);
  assert.deepEqual(c.rules.slice(0,3),['DOMAIN,git.example.org,DIRECT','DOMAIN-SUFFIX,dev.example.org,DIRECT','IP-CIDR,192.0.2.3/32,DIRECT,no-resolve']);
  assert(c.rules.includes('IP-CIDR6,2001:db8::/48,DIRECT,no-resolve'));
  assert.deepEqual(c.rules.slice(-4),['PROCESS-PATH,'+app.id+',DIRECT','IP-CIDR6,::/0,REJECT,no-resolve','NETWORK,udp,REJECT','MATCH,Zphone-Test']);
  assert.equal(c.sniffer['override-destination'],false);
  assert.equal(c.tun['strict-route'],true);
  assert(c.dns.nameserver.every(u=>u.endsWith('#Zphone-Test')));
  const all=coreConfig(profile,{...opts,split:{...split,mode:'all',compatibility:false}});
  assert(!all.tun['route-exclude-address'].includes(opts.workRoutes[0]));
  assert.equal(all['find-process-mode'],'off');
  assert.equal(all.rules[0],c.rules[0]);
  const isolated=coreConfig(profile,{...opts,mode:'isolated'});
  assert.equal(isolated.sniffer,undefined);
  assert(!isolated.rules.some(r=>r.includes('DIRECT')));
  assert.deepEqual(isolated.tun['route-exclude-address'],['192.0.2.1/32']);
});
const adapter={Name:'Work',InterfaceDescription:'WireGuard Tunnel',ifIndex:8,Status:'Up'};
const state={adapters:[adapter],routedInterfaces:[3],routes:[{InterfaceIndex:8,DestinationPrefix:'10.16.0.0/16'}]};
test('coexistence opts into corporate split routes, not full VPNs or unknown route tables',()=>{
  assert.deepEqual(workNetwork(state).conflicts,[adapter]);
  assert.deepEqual(workNetwork(state,split),{conflicts:[],workRoutes:['10.16.0.0/16']});
  for(const override of [{routedInterfaces:[8]},{routes:[]},{routes:undefined},{adapters:[{...adapter,Name:'ZphoneTest'}]}])
    assert.equal(workNetwork({...state,...override},split).conflicts.length,1);
  for(const DestinationPrefix of ['0.0.0.0/0','128.0.0.0/1','::/1','172.16.0.0/12,REJECT','172.16.0.0/11','192.168.0.0/13','203.0.113.1/32']){
    const routes=[...state.routes,{InterfaceIndex:8,DestinationPrefix}];
    assert.equal(workNetwork({...state,routes},split).conflicts.length,1);
  }
  const routes=[...state.routes,{InterfaceIndex:8,DestinationPrefix:'fd00:ab::/48'},{InterfaceIndex:3,DestinationPrefix:'0.0.0.0/0'}];
  assert.deepEqual(workNetwork({...state,routes},split).workRoutes,['10.16.0.0/16','fd00:ab::/48']);
});
