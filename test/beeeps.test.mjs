import test from 'node:test';
import assert from 'node:assert/strict';
import {beeepsConfig,coreConfig,publicProfiles,validateBundle,candidates} from '../shared/profiles.mjs';

const cert='-----BEGIN CERTIFICATE-----\nAQID\n-----END CERTIFICATE-----';
const fixture={id:'qa',location:'FIN',protocol:'BEEEPS',server:'192.0.2.1',port:12345,sni:'qa.invalid',
  ipv6:true,ca:cert,cert,privateKey:cert.replaceAll('CERTIFICATE','PRIVATE KEY')};
const bundle=p=>validateBundle({scope:'test',format:'zphone-test-v1',profiles:[p]});
const local={port:23456,password:'local-password-for-tests'};
const opts={port:19001,apiPort:19002,secret:'local-api-test-secret',mode:'vpn'};
test('BEEEPS is a separate profile with no public secrets',()=>{
  const b=bundle(fixture),p=b.profiles[0];
  assert.deepEqual(publicProfiles(b),[{id:'qa',location:'FIN',protocol:'BEEEPS',country:'FI'}]);
  assert.equal(candidates(b.profiles,'FIN','BEEEPS').length,1);
  assert.deepEqual(candidates(b.profiles,'AMS','BEEEPS'),[]);
  assert.equal(p.ipv6,false);
  const cfg=coreConfig(p,{...opts,beeeps:local});
  assert.deepEqual(cfg.proxies[0],{name:'Zphone-Test',type:'socks5',server:'127.0.0.1',port:local.port,username:'zphone',password:local.password,udp:true});
  assert.ok(cfg.tun['route-exclude-address'].includes(p.server+'/32'));
  assert.ok(!JSON.stringify(cfg).includes('-----BEGIN'));
  assert.equal(cfg.dns.ipv6,false);
  assert.ok(!cfg.rules.includes('NETWORK,udp,REJECT'));
  const helper=beeepsConfig(p,local.password);
  assert.equal(helper.key,p.privateKey);
  assert.equal(helper.serverName,p.sni);
  assert.equal(helper.role,'client');
  assert.ok(!('benchmark' in helper));
});
test('BEEEPS does not fallback to another protocol or accept downgrade options',()=>{
  for(const patch of [{privateKey:''},{cert:''},{ca:12},{sni:''},{group:'classic'},{benchmark:true},{server:'qa.invalid'}]){
    assert.throws(()=>bundle({...fixture,...patch}));
  }
  assert.throws(()=>coreConfig(fixture,opts));
  assert.throws(()=>coreConfig(fixture,{...opts,beeeps:{...local,port:0}}));
});
