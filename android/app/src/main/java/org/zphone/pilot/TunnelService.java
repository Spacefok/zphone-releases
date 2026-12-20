package org.zphone.pilot;

import android.app.Notification;
import android.app.NotificationChannel;
import android.app.NotificationManager;
import android.app.PendingIntent;
import android.content.Intent;
import android.content.SharedPreferences;
import android.net.VpnService;
import android.net.ConnectivityManager;
import android.net.Network;
import android.net.NetworkCapabilities;
import android.net.NetworkRequest;
import android.os.ParcelFileDescriptor;
import android.os.Handler;
import android.os.Looper;
import android.os.PowerManager;
import android.os.SystemClock;
import android.system.Os;
import org.json.JSONArray;
import org.json.JSONObject;
import hev.htproxy.TProxyService;
import java.io.File;
import java.net.HttpURLConnection;
import java.net.ServerSocket;
import java.net.URL;
import java.net.URLEncoder;
import java.nio.charset.StandardCharsets;
import java.nio.file.Files;
import java.util.ArrayList;
import java.util.Comparator;
import java.util.UUID;
import java.util.concurrent.Executors;
import java.util.concurrent.ExecutorService;
import java.util.concurrent.atomic.AtomicInteger;

public class TunnelService extends VpnService {
    private static final String ACTION_STOP="org.zphone.pilot.STOP";
    private static final String VPN_DNS_ADDRESS="198.18.0.2";
    private static volatile TunnelService instance;
    private static volatile JSONObject connection=object("status","off");
    private final ExecutorService worker=Executors.newSingleThreadExecutor();
    private final AtomicInteger generation=new AtomicInteger();
    private volatile ChildProcess core,naive,beeeps;
    private ConnectivityManager.NetworkCallback beeepsNetwork;
    private ConnectivityManager.NetworkCallback beeepsAlternatives;
    private ConnectivityManager.NetworkCallback retainedCellular;
    private SharedPreferences.OnSharedPreferenceChangeListener relayPreference;
    private ArrayList<JSONObject> choices;
    private String lastProfile;
    private Diagnostics logger;
    private File naiveFile;
    private ParcelFileDescriptor tunnel;
    private boolean tunnelStarted;
    private final Handler notificationHandler=new Handler(Looper.getMainLooper());
    private final TunnelTraffic traffic=new TunnelTraffic();
    private boolean foregroundActive;
    private volatile String notificationRoute="";
    private long connectedAt;
    private boolean statsFailed;
    private final Runnable notificationTick=new Runnable(){@Override public void run(){
        if(!foregroundActive)return;
        synchronized(traffic){if(tunnelStarted)sampleTraffic();}
        refreshNotification();notificationHandler.postDelayed(this,2000);
    }};
    private int port,apiPort;
    private String secret;
    private File configFile,tunnelFile,coreLog;
    private String stage="startup";
    private static JSONObject object(String key,Object value){try{return new JSONObject().put(key,value);}catch(Exception e){throw new IllegalStateException(e);}}
    static JSONObject snapshot(){try{return new JSONObject(connection.toString());}catch(Exception e){return object("status","off");}}
    static final class ProbeAccess {
        private final TunnelService owner;private final int token,apiPort;private final String secret;private final ChildProcess core;final int port;final String location,protocol;
        ProbeAccess(TunnelService owner){this.owner=owner;this.token=owner.generation.get();this.port=owner.port;this.apiPort=owner.apiPort;this.secret=owner.secret;this.core=owner.core;JSONObject route=connection.optJSONObject("route");location=route==null?"":route.optString("location");protocol=route==null?"":route.optString("protocol");}
        boolean valid(){return instance==owner&&owner.core==core&&owner.generation.get()==token&&connection.optString("status").equals("connected");}
        JSONObject dns(String host,String type) throws Exception {
            if(!valid()||!ServiceProbe.HOSTS.contains(host)||!type.matches("A|AAAA"))throw new Exception("Probe unavailable");
            return owner.api("/dns/query?name="+URLEncoder.encode(host,"UTF-8")+"&type="+type,4500,apiPort,secret);
        }
    }
    static ProbeAccess probeAccess(){TunnelService value=instance;return value!=null&&connection.optString("status").equals("connected")?new ProbeAccess(value):null;}
    static boolean running(){String s=connection.optString("status");return s.equals("connecting")||s.equals("checking")||s.equals("recovering")||s.equals("connected")||s.equals("disconnecting");}
    private static synchronized void publish(JSONObject next){connection=next;MainActivity.notifyState();}
    private void update(String status,JSONObject profile,Integer latency,String error){
        try{JSONObject next=new JSONObject().put("status",status).put("mode","vpn");
            if(profile!=null)next.put("route",Protocols.publicRoute(profile));
            if(latency!=null)next.put("latency",latency);if(error!=null)next.put("error",error);
            JSONObject info=new JSONObject().put("status",status);if(profile!=null){info.put("location",profile.optString("location")).put("protocol",profile.optString("protocol"));notificationRoute=Countries.name(Countries.country(profile.opt("location"),profile.has("country"),profile.opt("country")))+" · "+profile.optString("protocol");}if(latency!=null)info.put("latency",latency);logger.write("connection.state",info);publish(next);notificationHandler.post(this::refreshNotification);
        }catch(Exception ignored){}
    }
    @Override public void onCreate(){super.onCreate();instance=this;logger=Diagnostics.get(this);
        NotificationManager manager=(NotificationManager)getSystemService(NOTIFICATION_SERVICE);manager.createNotificationChannel(new NotificationChannel("vpn","VPN-подключение",NotificationManager.IMPORTANCE_LOW));
    }
    @Override public int onStartCommand(Intent intent,int flags,int startId){
        if(intent!=null&&ACTION_STOP.equals(intent.getAction())){logger.write("notification.disconnect",new JSONObject());disconnect();return START_NOT_STICKY;}
        if(foregroundActive)return START_NOT_STICKY;
        traffic.reset();notificationRoute="";connectedAt=0;statsFailed=false;
        int token=generation.incrementAndGet();update("connecting",null,null,null);
        startForeground(1,notification());foregroundActive=true;notificationHandler.postDelayed(notificationTick,2000);
        worker.execute(()->connect(token,false));return START_NOT_STICKY;
    }
    private void sampleTraffic(){try{traffic.sample(TProxyService.TProxyGetStats(),SystemClock.elapsedRealtime());}catch(Exception e){if(!statsFailed){statsFailed=true;logger.write("traffic.unavailable",object("errorType",e.getClass().getSimpleName()));}}}
    private Notification notification(){
        String status=connection.optString("status");boolean connected=status.equals("connected");
        if(connected&&connectedAt==0)connectedAt=System.currentTimeMillis();
        String label=status.equals("recovering")?"Восстанавливаем соединение":status.equals("checking")?"Проверяем интернет":status.equals("disconnecting")?"Отключаемся":status.equals("error")?"Ошибка подключения":status.equals("off")?"Отключено":connected?"Подключено":"Подключаемся";
        TunnelTraffic.Snapshot totals=traffic.snapshot();
        String rates="↑ "+TunnelTraffic.bytes(totals.uploadRate)+"/с   ↓ "+TunnelTraffic.bytes(totals.downloadRate)+"/с";
        String total="↑ "+TunnelTraffic.bytes(totals.uploaded)+"   ↓ "+TunnelTraffic.bytes(totals.downloaded);
        PendingIntent open=PendingIntent.getActivity(this,0,new Intent(this,MainActivity.class).addFlags(Intent.FLAG_ACTIVITY_SINGLE_TOP|Intent.FLAG_ACTIVITY_CLEAR_TOP),PendingIntent.FLAG_IMMUTABLE|PendingIntent.FLAG_UPDATE_CURRENT);
        PendingIntent stop=PendingIntent.getService(this,1,new Intent(this,TunnelService.class).setAction(ACTION_STOP),PendingIntent.FLAG_IMMUTABLE|PendingIntent.FLAG_UPDATE_CURRENT);
        Notification.Builder builder=new Notification.Builder(this,"vpn").setSmallIcon(R.drawable.ic_notification).setContentTitle(notificationRoute.isEmpty()?"Zphone":notificationRoute)
            .setContentText(connected?rates:label).setSubText(total).setStyle(new Notification.BigTextStyle().bigText(label+"\n"+(connected?rates+"\n":"")+"Всего: "+total))
            .setContentIntent(open).setOngoing(true).setOnlyAlertOnce(true).setCategory(Notification.CATEGORY_SERVICE).setVisibility(Notification.VISIBILITY_PRIVATE)
            .addAction(new Notification.Action.Builder(android.R.drawable.ic_menu_close_clear_cancel,"Отключить",stop).build());
        if(android.os.Build.VERSION.SDK_INT>=31)builder.setForegroundServiceBehavior(Notification.FOREGROUND_SERVICE_IMMEDIATE);
        if(connectedAt>0)builder.setWhen(connectedAt).setUsesChronometer(true);else builder.setShowWhen(false);
        return builder.build();
    }
    private void refreshNotification(){if(foregroundActive)((NotificationManager)getSystemService(NOTIFICATION_SERVICE)).notify(1,notification());}
    private void endNotification(){notificationHandler.post(()->{foregroundActive=false;notificationHandler.removeCallbacks(notificationTick);stopForeground(STOP_FOREGROUND_REMOVE);});}
    private void recover(int token){
        if(token!=generation.get())return;
        PowerManager.WakeLock lock=null;
        try{
            // Only protect the first part of a recovery, never a healthy or idle tunnel.
            PowerManager power=getSystemService(PowerManager.class);
            if(power!=null){
                lock=power.newWakeLock(PowerManager.PARTIAL_WAKE_LOCK,"Zphone:reconnect");
                lock.setReferenceCounted(false);
                lock.acquire(30_000L);
            }
        }catch(SecurityException denied){
            logger.write("recovery.power_unavailable",object("errorType","SecurityException"));
        }
        try{
            if(token==generation.get())connect(token,true);
        }finally{
            if(lock!=null&&lock.isHeld())lock.release();
        }
    }
    private void connect(int token,boolean restoring){
        try{
            cleanup();if(token!=generation.get())return;
            logNetwork();
            if(!restoring){JSONObject bundle=new ProfileStore(this).read();if(bundle==null)throw new Exception("Подключения отсутствуют.");
            var prefs=getSharedPreferences("settings",MODE_PRIVATE);String location=prefs.getString("location","auto"),protocol=prefs.getString("protocol","auto");
            JSONArray profiles=bundle.getJSONArray("profiles");choices=new ArrayList<>();
            for(int i=0;i<profiles.length();i++){JSONObject p=profiles.getJSONObject(i);if((location.equals("auto")||location.equals(p.getString("location")))&&(protocol.equals("auto")||protocol.equals(p.getString("protocol"))))choices.add(p);}
            choices.sort(Comparator.comparingInt(p->Protocols.ALL.indexOf(p.optString("protocol"))));
            }else choices.sort(Comparator.comparingInt(p->p.optString("id").equals(lastProfile)?0:1));
            if(choices.isEmpty())throw new Exception("Нет доступа для выбранного протокола и локации.");
            boolean fastRetry=restoring&&"BEEEPS".equals(choices.get(0).optString("protocol"));
            for(int attempt=0;attempt<(restoring?5:1);attempt++){
            if(restoring){
                int delay=RecoveryDelay.retryMs(fastRetry,attempt);
                update("recovering",null,null,null);logger.write("recovery.wait",new JSONObject().put("attempt",attempt+1).put("delayMs",delay));
                if(!RecoveryDelay.await(delay,()->token==generation.get(),SystemClock::elapsedRealtime,Thread::sleep))return;
            }
            for(int i=0;i<choices.size();i++){
                if(token!=generation.get())return;
                if(restoring)recoveryPreflight();
                if(token!=generation.get())return;
                JSONObject p=choices.get(i);update(restoring||i>0?"recovering":"connecting",p,null,null);
                try{
                    stage="core";
                    startCore(p,token);if(token!=generation.get()){cleanup();return;}
                    stage="reachability";
                    update("checking",p,null,null);int latency=health();
                    if(token!=generation.get()){cleanup();return;}
                    if(restoring)recoveryPreflight();
                    if(token!=generation.get()){cleanup();return;}
                    stage="android-tunnel";startTunnel();Thread.sleep(250);
                    if(!TProxyService.TProxyIsRunning())throw new Exception("VPN tunnel failed");
                    stage="vpn-reachability";latency=health();
                    if(token!=generation.get()){cleanup();return;}
                    lastProfile=p.getString("id");if(restoring)logger.write("recovery.success",new JSONObject().put("attempt",attempt+1).put("location",p.getString("location")).put("protocol",p.getString("protocol")));
                    update("connected",p,latency,null);monitor(token,p);return;
                }catch(Exception error){reportFailure(p,error);cleanup();if(token!=generation.get())return;}
            }
            }
            if(restoring)throw new Exception("Не удалось восстановить соединение после пяти попыток. Повторите подключение.");
            String reason=stage.equals("core")?"Не удалось запустить сетевое ядро.":stage.equals("android-tunnel")?"Не удалось запустить VPN Android.":"Сервер не ответил в этой сети.";
            throw new Exception(reason+" Ручной выбор протокола сохранён.");
        }catch(Exception error){if(token!=generation.get())return;logger.write(restoring?"recovery.failed":"connection.failed",object("errorType",error.getClass().getSimpleName()));update("error",null,null,error.getMessage());try{cleanup();}catch(Exception e){logger.write("cleanup.failed",object("errorType",e.getClass().getSimpleName()));}endNotification();stopSelf();}
    }
    private void recoveryPreflight() throws Exception {
        if(VpnService.prepare(this)!=null)throw new Exception("Разрешение VPN отозвано. Подключите Zphone вручную.");
        ConnectivityManager manager=(ConnectivityManager)getSystemService(CONNECTIVITY_SERVICE);
        for(Network network:manager.getAllNetworks()){NetworkCapabilities caps=manager.getNetworkCapabilities(network);if(caps!=null&&caps.hasTransport(NetworkCapabilities.TRANSPORT_VPN))throw new Exception("Работает другой VPN. Автоматическое восстановление остановлено.");}
    }
    private int freePort() throws Exception {try(ServerSocket s=new ServerSocket(0,1,java.net.InetAddress.getByName("127.0.0.1"))){return s.getLocalPort();}}
    private void startCore(JSONObject p,int token) throws Exception {
        port=freePort();apiPort=freePort();secret=UUID.randomUUID().toString();
        int naivePort=p.getString("protocol").equals("NaiveProxy")?startNaive(p,token):0;
        String localPassword=null;
        if(p.getString("protocol").equals("BEEEPS")){
            localPassword=UUID.randomUUID().toString();
            naivePort=startBeeeps(p,token,localPassword);
        }
        JSONObject proxy=Protocols.proxy(p,naivePort,localPassword);
        JSONObject dns=new JSONObject().put("enable",true).put("ipv6",Protocols.supportsIpv6(p)).put("respect-rules",true).put("enhanced-mode","redir-host").put("nameserver",new JSONArray().put("https://1.1.1.1/dns-query").put("https://1.0.0.1/dns-query")).put("proxy-server-nameserver",new JSONArray().put("https://1.1.1.1/dns-query"));
        JSONArray rules=new JSONArray().put("DST-PORT,53,Zphone-DNS");
        // Only plain DNS reaches the local resolver; Android must not upgrade it to public DoT.
        rules.put("IP-CIDR,"+VPN_DNS_ADDRESS+"/32,REJECT,no-resolve");
        if(!Protocols.supportsIpv6(p))rules.put("IP-CIDR6,::/0,REJECT,no-resolve");
        if(p.getString("protocol").equals("NaiveProxy"))rules.put("NETWORK,udp,REJECT");
        rules.put("MATCH,Zphone-Test");
        JSONObject config=new JSONObject().put("mixed-port",port).put("bind-address","127.0.0.1").put("allow-lan",false).put("external-controller","127.0.0.1:"+apiPort).put("secret",secret).put("mode","rule").put("log-level","silent").put("ipv6",true).put("find-process-mode","off").put("tun",object("enable",false)).put("dns",dns).put("proxies",new JSONArray().put(proxy).put(new JSONObject().put("name","Zphone-DNS").put("type","dns"))).put("rules",rules);
        // Android JSON escapes solidus; the core's YAML parser requires plain solidus.
        String json=config.toString().replace("\\/","/");
        File dir=new File(getFilesDir(),"session");if(!dir.exists()&&!dir.mkdirs())throw new Exception("Private directory unavailable");configFile=new File(dir,"session.json");Files.write(configFile.toPath(),json.getBytes(StandardCharsets.UTF_8));Os.chmod(configFile.getAbsolutePath(),0600);
        File binary=new File(getApplicationInfo().nativeLibraryDir,"libmihomo.so");
        coreLog=new File(dir,"core.log");
        core=ChildProcess.start(binary,coreLog,"-d",dir.getAbsolutePath(),"-f",configFile.getAbsolutePath());
        for(int i=0;i<60;i++){if(token!=generation.get())throw new Exception("Cancelled");if(!core.isAlive())throw new Exception("Core exited");try{api("/proxies/Zphone-Test",1200);return;}catch(Exception ignored){Thread.sleep(100);}}
        throw new Exception("Core timeout");
    }
    private int startBeeeps(JSONObject p,int token,String password) throws Exception {
        int listen=freePort();
        File binary=new File(getApplicationInfo().nativeLibraryDir,"libbeeeps.so");
        boolean qa="org.zphone.preview.beeepsqa".equals(getPackageName());
        ChildProcess child=ChildProcess.start(binary,qa?new File(getCacheDir(),"beeeps-qa.log"):new File("/dev/null"),"-");
        beeeps=child;
        JSONObject config=Protocols.beeeps(p,listen,password);
        if(qa)config.put("voiceQA",true);
        child.sendLine(config.toString());
        for(int i=0;i<60;i++){
            if(token!=generation.get()||!child.isAlive())throw new Exception("BEEEPS stopped");
            try(java.net.Socket s=new java.net.Socket()){s.connect(new java.net.InetSocketAddress("127.0.0.1",listen),300);}
            catch(java.io.IOException pending){Thread.sleep(100);continue;}
            ConnectivityManager manager=getSystemService(ConnectivityManager.class);
            // Android can report the same VPN Network while changing its physical transport.
            class RelayCallback extends ConnectivityManager.NetworkCallback {
                private long previous;
                private long standby;
                private int transport=-1;
                private long physical(Network network,NetworkCapabilities caps,int type){
                    if(!caps.hasTransport(NetworkCapabilities.TRANSPORT_VPN))return network.getNetworkHandle();
                    return otherNetwork(type);
                }
                private long otherNetwork(int type){
                    long result=0;
                    for(Network n:manager.getAllNetworks()){
                        NetworkCapabilities c=manager.getNetworkCapabilities(n);
                        if(c==null||!c.hasTransport(type)||c.hasTransport(NetworkCapabilities.TRANSPORT_VPN)
                            ||!c.hasCapability(NetworkCapabilities.NET_CAPABILITY_INTERNET)
                            ||!c.hasCapability(NetworkCapabilities.NET_CAPABILITY_VALIDATED))continue;
                        if(result!=0)return 0; // Ambiguous: use the OS default.
                        result=n.getNetworkHandle();
                    }
                    return result;
                }
                synchronized void alternate(){alternate(false);}
                synchronized void alternate(boolean recheckCellular){
                    if(token!=generation.get()||child!=beeeps||previous==0)return;
                    int type=transport==NetworkCapabilities.TRANSPORT_WIFI?NetworkCapabilities.TRANSPORT_CELLULAR:
                        transport==NetworkCapabilities.TRANSPORT_CELLULAR?NetworkCapabilities.TRANSPORT_WIFI:-1;
                    long next=type<0?0:otherNetwork(type);
                    if(next==previous)next=0;
                    // A previously expired passive path may now be usable on the same handle.
                    if(next==standby&&!(recheckCellular&&type==NetworkCapabilities.TRANSPORT_CELLULAR&&next!=0))return;
                    try{
                        child.sendLine("standby "+Long.toUnsignedString(next));
                        standby=next;
                    }catch(java.io.IOException ignored){/* Child exit is checked by monitor. */}
                }
                @Override public synchronized void onCapabilitiesChanged(Network network,NetworkCapabilities caps){
                    int next=caps.hasTransport(NetworkCapabilities.TRANSPORT_WIFI)?NetworkCapabilities.TRANSPORT_WIFI:
                        caps.hasTransport(NetworkCapabilities.TRANSPORT_CELLULAR)?NetworkCapabilities.TRANSPORT_CELLULAR:
                        caps.hasTransport(NetworkCapabilities.TRANSPORT_ETHERNET)?NetworkCapabilities.TRANSPORT_ETHERNET:-1;
                    if(next<0||token!=generation.get()||child!=beeeps)return;
                    long handle=physical(network,caps,next);
                    if(transport==next&&previous==handle)return;
                    boolean changed=transport>=0;
                    transport=next;previous=handle;
                    try{
                        child.sendLine("migrate "+Long.toUnsignedString(handle));
                        if(changed)logger.write("beeeps.network_changed",object("networkType",next==NetworkCapabilities.TRANSPORT_WIFI?"wifi":next==NetworkCapabilities.TRANSPORT_CELLULAR?"mobile":"ethernet"));
                    }
                    catch(java.io.IOException ignored){/* The health monitor handles child exit. */}
                    alternate();
                }
            }
            RelayCallback callback=new RelayCallback();
            manager.registerDefaultNetworkCallback(callback);
            beeepsNetwork=callback;
            ConnectivityManager.NetworkCallback alternatives=new ConnectivityManager.NetworkCallback(){
                @Override public void onCapabilitiesChanged(Network n,NetworkCapabilities caps){callback.alternate();}
                @Override public void onLost(Network n){callback.alternate();}
            };
            NetworkRequest request=new NetworkRequest.Builder()
                .addCapability(NetworkCapabilities.NET_CAPABILITY_INTERNET)
                .addCapability(NetworkCapabilities.NET_CAPABILITY_NOT_VPN).build();
            manager.registerNetworkCallback(request,alternatives);
            beeepsAlternatives=alternatives;
            SharedPreferences prefs=getSharedPreferences("settings",MODE_PRIVATE);
            Runnable applyReserve=()->{
                if(token==generation.get()&&child==beeeps)
                    setReserve(manager,prefs.getBoolean(SettingsStore.ACTIVE_RELAY,false),()->callback.alternate(true));
            };
            relayPreference=(store,key)->{
                if(SettingsStore.ACTIVE_RELAY.equals(key)&&token==generation.get())worker.execute(applyReserve);
            };
            prefs.registerOnSharedPreferenceChangeListener(relayPreference);
            applyReserve.run();
            return listen;
        }
        throw new Exception("BEEEPS timeout");
    }
    // Serialized with BEEEPS startup and teardown. This request never changes
    // the default route or the user's mobile data setting.
    private void setReserve(ConnectivityManager manager,boolean enabled,Runnable ready){
        if(!enabled){
            if(retainedCellular!=null){
                try{manager.unregisterNetworkCallback(retainedCellular);}catch(IllegalArgumentException ignored){}
                retainedCellular=null;
            }
            return;
        }
        if(retainedCellular!=null)return;
        NetworkRequest cellular=new NetworkRequest.Builder()
            .addTransportType(NetworkCapabilities.TRANSPORT_CELLULAR)
            .addCapability(NetworkCapabilities.NET_CAPABILITY_INTERNET)
            .addCapability(NetworkCapabilities.NET_CAPABILITY_NOT_VPN).build();
        ConnectivityManager.NetworkCallback hold=new ConnectivityManager.NetworkCallback(){
            private Network validated;
            @Override public void onCapabilitiesChanged(Network n,NetworkCapabilities caps){
                if(!caps.hasCapability(NetworkCapabilities.NET_CAPABILITY_VALIDATED)
                    ||!caps.hasCapability(NetworkCapabilities.NET_CAPABILITY_FOREGROUND)){validated=null;return;}
                if(!n.equals(validated)){validated=n;ready.run();}
            }
            @Override public void onLost(Network n){if(n.equals(validated))validated=null;}
        };
        try{
            manager.requestNetwork(cellular,hold);
            retainedCellular=hold;
        }catch(RuntimeException unavailable){
            // Permission or network request quota unavailable: stay passive.
            logger.write("beeeps.reserve_unavailable",new JSONObject());
        }
    }
    private int startNaive(JSONObject p,int token) throws Exception {
        int listen=freePort();File dir=new File(getFilesDir(),"session");if(!dir.exists()&&!dir.mkdirs())throw new Exception("Private directory unavailable");
        naiveFile=new File(dir,"naive.json");Files.write(naiveFile.toPath(),Protocols.naive(p,listen).toString().getBytes(StandardCharsets.UTF_8));Os.chmod(naiveFile.getAbsolutePath(),0600);
        File binary=new File(getApplicationInfo().nativeLibraryDir,"libnaive.so");
        naive=ChildProcess.start(binary,new File("/dev/null"),naiveFile.getAbsolutePath());
        for(int i=0;i<60;i++){
            if(token!=generation.get()||!naive.isAlive())throw new Exception("NaiveProxy stopped");
            try(java.net.Socket s=new java.net.Socket()){s.connect(new java.net.InetSocketAddress("127.0.0.1",listen),300);return listen;}catch(java.io.IOException ignored){Thread.sleep(100);}
        }
        throw new Exception("NaiveProxy timeout");
    }
    private void reportFailure(JSONObject profile,Exception error){
        try{JSONObject info=new JSONObject().put("stage",stage).put("location",profile.optString("location")).put("protocol",profile.optString("protocol")).put("errorType",error.getClass().getSimpleName()).put("errorCode",NetworkFailure.code(error));if(error instanceof NetworkFailure)info.put("httpStatus",((NetworkFailure)error).httpStatus);logger.write("connection.attempt_failed",info);}catch(Exception ignored){}
        if((getApplicationInfo().flags&android.content.pm.ApplicationInfo.FLAG_DEBUGGABLE)==0)return;
        String detail=stage+": "+error.getClass().getSimpleName()+": "+error.getMessage();
        try{if(coreLog!=null&&coreLog.exists()&&coreLog.length()<8192)detail+=" "+new String(Files.readAllBytes(coreLog.toPath()),StandardCharsets.UTF_8);}catch(Exception ignored){}
        for(String key:new String[]{"password","username","server","sni","clientRandomPrefix","fingerprint","privateKey","publicKey","presharedKey","obfsPassword","ip"}){String value=profile.optString(key);if(!value.isEmpty())detail=detail.replace(value,"[private]");}
        JSONObject awg=profile.optJSONObject("awg");if(awg!=null)detail=detail.replace(awg.optString("header-protection-key"),"[private]");
        android.util.Log.w("ZphoneTest",detail.substring(0,Math.min(detail.length(),1200)));
    }
    private JSONObject api(String route,int timeout) throws Exception {
        return api(route,timeout,apiPort,secret);
    }
    private JSONObject api(String route,int timeout,int apiPort,String secret) throws Exception {
        HttpURLConnection connection=(HttpURLConnection)new URL("http://127.0.0.1:"+apiPort+route).openConnection();
        connection.setRequestProperty("Authorization","Bearer "+secret);connection.setConnectTimeout(timeout);connection.setReadTimeout(timeout);
        try{
            int code=connection.getResponseCode();
            if(code!=200){String body="";try(var error=connection.getErrorStream()){if(error!=null)body=new String(readBounded(error,2048),StandardCharsets.UTF_8);}throw NetworkFailure.fromCore(code,body);}
            try(var stream=connection.getInputStream()){byte[] data=readBounded(stream,32768);return new JSONObject(new String(data,StandardCharsets.UTF_8));}
        }finally{connection.disconnect();}
    }
    static byte[] readBounded(java.io.InputStream stream,int limit) throws Exception {
        java.io.ByteArrayOutputStream output=new java.io.ByteArrayOutputStream();byte[] buffer=new byte[4096];int n;
        while((n=stream.read(buffer))!=-1){if(output.size()+n>limit)throw new Exception("Файл слишком большой.");output.write(buffer,0,n);}return output.toByteArray();
    }
    private int health() throws Exception {
        return health(8000);
    }
    private int health(int timeout) throws Exception {
        final int token=generation.get(),apiPort=this.apiPort;final String secret=this.secret;final ChildProcess captured=core;final JSONObject route=connection.optJSONObject("route");
        return HealthCheck.check(url->api("/proxies/Zphone-Test/delay?timeout="+timeout+"&expected=200-299&url="+URLEncoder.encode(url,"UTF-8"),timeout+2000,apiPort,secret).getInt("delay"),
            ()->generation.get()==token&&core==captured&&captured!=null,result->{
                try{JSONObject data=new JSONObject().put("stage","health").put("attempt",result.target).put("transport","proxy").put("phase","request").put("ok",result.error==null).put("durationMs",result.durationMs);
                    if(route!=null)data.put("location",route.optString("location")).put("protocol",route.optString("protocol"));
                    if(result.error==null)data.put("latency",result.latency);else data.put("errorCode",NetworkFailure.code(result.error));
                    logger.write("health.check",data);
                }catch(Exception ignored){}
            },timeout+3000L);
    }
    private void logNetwork(){
        try{ConnectivityManager manager=(ConnectivityManager)getSystemService(CONNECTIVITY_SERVICE);NetworkCapabilities caps=manager.getNetworkCapabilities(manager.getActiveNetwork());
            String type=caps==null?"none":caps.hasTransport(NetworkCapabilities.TRANSPORT_VPN)?"vpn":caps.hasTransport(NetworkCapabilities.TRANSPORT_WIFI)?"wifi":caps.hasTransport(NetworkCapabilities.TRANSPORT_CELLULAR)?"mobile":caps.hasTransport(NetworkCapabilities.TRANSPORT_ETHERNET)?"ethernet":"other";
            logger.write("network.snapshot",new JSONObject().put("networkType",type).put("validated",caps!=null&&caps.hasCapability(NetworkCapabilities.NET_CAPABILITY_VALIDATED)).put("otherVpn",caps!=null&&caps.hasTransport(NetworkCapabilities.TRANSPORT_VPN)));
        }catch(Exception error){logger.write("network.snapshot_failed",object("errorType",error.getClass().getSimpleName()));}
    }
    private void startTunnel() throws Exception {
        Builder builder=new Builder().setSession("Zphone").setMtu(1400).addAddress("198.18.0.1",30).addAddress("fd86:ea04:1111::1",126).addRoute("0.0.0.0",0).addRoute("::",0).addDnsServer(VPN_DNS_ADDRESS);
        SplitTunnel.apply(this,builder);builder.setBlocking(false);tunnel=builder.establish();if(tunnel==null)throw new Exception("VPN permission revoked");
        String config="tunnel:\n  mtu: 1400\n  ipv4: 198.18.0.1\n  ipv6: 'fd86:ea04:1111::1'\nsocks5:\n  address: 127.0.0.1\n  port: "+port+"\n  udp: udp\nmisc:\n  log-level: error\n  log-file: /dev/null\n";
        tunnelFile=new File(getFilesDir(),"session/tunnel.yml");Files.write(tunnelFile.toPath(),config.getBytes(StandardCharsets.UTF_8));
        // JNI borrows this descriptor; close it only after the worker has stopped.
        if(!TProxyService.TProxyStartService(tunnelFile.getAbsolutePath(),tunnel.getFd()))throw new Exception("Tunnel not started");
        synchronized(traffic){traffic.beginTunnel(SystemClock.elapsedRealtime());tunnelStarted=true;}
    }
    private void monitor(int token,JSONObject p){new Thread(()->{
        boolean fast="BEEEPS".equals(p.optString("protocol"));
        int failures=0;long nextProbe=0,nextCheck=SystemClock.elapsedRealtime()+RecoveryDelay.monitorMs(fast,0);
        while(token==generation.get()){
            if(SystemClock.elapsedRealtime()>=nextProbe){ServiceProbe.schedule(this,logger);nextProbe=SystemClock.elapsedRealtime()+60000;}
            try{
                Thread.sleep(fast&&failures>0?RecoveryDelay.monitorMs(true,failures):5000);
                if(token!=generation.get())return;
                if(core==null||!core.isAlive()||(naive!=null&&!naive.isAlive())||(beeeps!=null&&!beeeps.isAlive())||!TProxyService.TProxyIsRunning())throw new Exception("Core stopped");
                if(SystemClock.elapsedRealtime()<nextCheck)continue;
                int latency=health(fast?4000:8000);
                nextCheck=SystemClock.elapsedRealtime()+RecoveryDelay.monitorMs(fast,0);
                failures=0;
                if(token==generation.get())update("connected",p,latency,null);
            }
            catch(Exception e){
                if(token!=generation.get())return;
                logger.write("health.failed",object("errorType",e.getClass().getSimpleName()));
                nextCheck=SystemClock.elapsedRealtime()+RecoveryDelay.monitorMs(fast,failures+1);
                if(++failures>=2&&generation.compareAndSet(token,token+1)){
                    update("recovering",p,null,null);logger.write("recovery.request",object("reason","health"));worker.execute(()->recover(token+1));return;
                }
            }
        }
    },"zphone-health").start();}
    static JSONObject diagnose(){try{TunnelService service=instance;if(service==null||!connection.optString("status").equals("connected"))throw new Exception();return new JSONObject().put("ok",true).put("latency",service.health());}catch(Exception e){try{return new JSONObject().put("ok",false).put("message","Ответ через соединение не получен.");}catch(Exception ignored){return object("ok",false);}}}
    private void cleanup(){
        boolean stopTunnel;
        synchronized(traffic){stopTunnel=tunnelStarted;if(tunnelStarted)sampleTraffic();tunnelStarted=false;traffic.pause();}
        if(stopTunnel){try{TProxyService.TProxyStopService();}catch(Throwable ignored){}}
        if(tunnel!=null){try{tunnel.close();}catch(Exception ignored){}tunnel=null;}
        Exception failure=null;
        if(relayPreference!=null){
            getSharedPreferences("settings",MODE_PRIVATE).unregisterOnSharedPreferenceChangeListener(relayPreference);
            relayPreference=null;
        }
        setReserve(getSystemService(ConnectivityManager.class),false,null);
        if(beeepsAlternatives!=null){
            try{getSystemService(ConnectivityManager.class).unregisterNetworkCallback(beeepsAlternatives);}
            catch(IllegalArgumentException ignored){}
            beeepsAlternatives=null;
        }
        if(beeepsNetwork!=null){
            try{getSystemService(ConnectivityManager.class).unregisterNetworkCallback(beeepsNetwork);}
            catch(IllegalArgumentException ignored){}
            beeepsNetwork=null;
        }
        if(beeeps!=null){try{beeeps.stop();beeeps=null;}catch(Exception e){failure=e;}}
        if(core!=null){try{core.stop();core=null;}catch(Exception e){failure=e;}}
        if(naive!=null){try{naive.stop();naive=null;}catch(Exception e){failure=e;}}
        if(failure!=null)throw new IllegalStateException("Не удалось остановить сетевое ядро.",failure);
        if(naiveFile!=null){naiveFile.delete();naiveFile=null;}
        if(configFile!=null){configFile.delete();configFile=null;}if(tunnelFile!=null){tunnelFile.delete();tunnelFile=null;}
        if(coreLog!=null){coreLog.delete();coreLog=null;}
    }
    static void disconnect(){TunnelService s=instance;if(s==null){publish(object("status","off"));return;}s.generation.incrementAndGet();s.update("disconnecting",null,null,null);s.worker.execute(()->{try{s.cleanup();s.update("off",null,null,null);}catch(Exception e){s.logger.write("cleanup.failed",object("errorType",e.getClass().getSimpleName()));s.update("error",null,null,e.getMessage());}finally{s.endNotification();s.stopSelf();}});}
    @Override public void onRevoke(){disconnect();}
    @Override public void onDestroy(){foregroundActive=false;notificationHandler.removeCallbacksAndMessages(null);generation.incrementAndGet();worker.execute(()->{try{cleanup();}catch(Exception e){logger.write("cleanup.failed",object("errorType",e.getClass().getSimpleName()));}});worker.shutdown();if(instance==this)instance=null;super.onDestroy();}
}
