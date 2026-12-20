package org.zphone.pilot;

import org.json.JSONObject;
import org.junit.Test;
import static org.junit.Assert.*;

public class BeeepsTest {
    private JSONObject fixture() throws Exception {
        String cert="-----BEGIN CERTIFICATE-----\nAQID\n-----END CERTIFICATE-----";
        return new JSONObject().put("id","qa").put("protocol","BEEEPS").put("location","FIN")
            .put("server","192.0.2.1").put("port",12345).put("sni","qa.invalid").put("ipv6",true)
            .put("cert",cert).put("ca",cert).put("privateKey",cert.replace("CERTIFICATE","PRIVATE KEY"));
    }
    @Test public void privateHelperOnly() throws Exception {
        JSONObject p=Protocols.validate(fixture());
        assertFalse(Protocols.supportsIpv6(p));
        String secret="local-password-for-tests";
        JSONObject proxy=Protocols.proxy(p,19191,secret);
        assertEquals("socks5",proxy.getString("type"));
        assertEquals("127.0.0.1",proxy.getString("server"));
        assertTrue(proxy.getBoolean("udp"));
        assertFalse(proxy.toString().contains("-----BEGIN"));
        assertFalse(Protocols.publicRoute(p).toString().contains("-----BEGIN"));
        JSONObject child=Protocols.beeeps(p,19191,secret);
        assertEquals("client",child.getString("role"));
        assertEquals(p.getString("privateKey"),child.getString("key"));
        assertFalse(child.has("group"));
        assertThrows(Exception.class,()->Protocols.proxy(p,0));
    }
    @Test public void refusesDowngradeAndBadKeys() throws Exception {
        assertThrows(Exception.class,()->Protocols.validate(fixture().put("group","classic")));
        assertThrows(Exception.class,()->Protocols.validate(fixture().put("benchmark",true)));
        assertThrows(Exception.class,()->Protocols.validate(fixture().put("privateKey","bad")));
    }
}
