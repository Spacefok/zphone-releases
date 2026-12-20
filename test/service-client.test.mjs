import test from 'node:test';
import assert from 'node:assert/strict';
import {EventEmitter} from 'node:events';
import {PassThrough} from 'node:stream';
import {startServiceClient,serviceOptions} from '../desktop/service-client.mjs';
import {coreConfig} from '../shared/profiles.mjs';

const config=coreConfig({protocol:'Mieru',server:'192.0.2.13',port:1234,username:'test',password:'fake'},
  {mode:'vpn',port:31777,apiPort:31778,secret:'test'.repeat(12)});

test('service protocol never sends a filename, an HTTP controller or an isolated connection',()=>{
  const options=serviceOptions(config);
  assert.deepEqual(Object.keys(options).sort(),['exclude','ipv6','pinDNS','port','proxy','rules','sniff','split']);
  assert.throws(()=>serviceOptions({...config,tun:{enable:false}}));
  assert.throws(()=>serviceOptions({...config,proxies:[...config.proxies,...config.proxies]}));
});

test('service bridge correlates health checks, handles timeouts and rejects calls on disconnect',async()=>{
  const child=Object.assign(new EventEmitter(),{stdin:new PassThrough(),stdout:new PassThrough()});
  const sent=[];
  child.stdin.on('data',data=>sent.push(JSON.parse(data)));
  const bridge=startServiceClient('test.exe',config,(file,args)=>{
    assert.equal(file,'test.exe');
    assert.deepEqual(args,['--client']);
    return child;
  });
  assert.equal(sent.shift().proxy.type,'mieru');
  const first=bridge.request('/connections',500),second=bridge.request('/proxies/Zphone-Test',500);
  child.stdout.write('{"id":2,"ok":true,"data":{"delay":12}}\n{"id":1,"ok":true,"data":{"uploadTotal":3}}\n');
  assert.equal((await second).delay,12);
  assert.equal((await first).uploadTotal,3);
  await assert.rejects(bridge.request('/connections',10));
  const pending=bridge.request('/connections',500);
  bridge.stop();
  await assert.rejects(pending);
  assert.deepEqual(sent.at(-1),{stop:true});
  await assert.rejects(bridge.request('/connections',500));
});
