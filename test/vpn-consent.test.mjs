import test from 'node:test';
import assert from 'node:assert/strict';
import fs from 'node:fs/promises';
import os from 'node:os';
import path from 'node:path';
import {EventEmitter} from 'node:events';
import {requestVpnConsent,consumeVpnRequest} from '../desktop/vpn-consent.cjs';

async function fixture(t){
  const dir=await fs.mkdtemp(path.join(os.tmpdir(),'zphone-request-'));
  t.after(()=>fs.rm(dir,{recursive:true,force:true}));
  const app=new EventEmitter();
  Object.assign(app,{getPath:()=>dir,quit(){app.quitting=true;},releaseSingleInstanceLock(){app.released=true;}});
  return app;
}
test('cancelled UAC leaves the app running without a pending connection',async t=>{
  const app=await fixture(t);
  await assert.rejects(requestVpnConsent(app,async()=>{throw Error('Cancelled');}),/отменено/);
  assert(!app.quitting);assert(!app.released);assert.equal(app.listenerCount('will-quit'),0);
  assert.equal(await consumeVpnRequest(app,[]),false);
  assert.equal(await consumeVpnRequest(app,['--zphone-vpn-request=../other']),false);
});
test('only an explicit VPN request survives relaunch, once and after shutdown',async t=>{
  const app=await fixture(t);
  let argv;
  await requestVpnConsent(app,async(_exe,args,opts)=>{
    assert.equal(opts.env.ZPHONE_CURRENT_EXE,process.execPath);
    assert.match(args.at(-1),/-Verb RunAs/);
    argv=[args.at(-1).match(/--zphone-vpn-request=[a-f0-9-]+/)[0]];
  });
  assert(app.quitting);assert(!app.released);
  assert.equal(await consumeVpnRequest(app,argv,1),false);
  app.emit('will-quit');assert(app.released);
  assert.equal(await consumeVpnRequest(app,argv,1),true);
  assert.equal(await consumeVpnRequest(app,argv,1),false);
});
