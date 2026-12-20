package org.zphone.pilot;

import java.util.concurrent.atomic.AtomicInteger;
import java.util.concurrent.atomic.AtomicLong;
import org.junit.Test;
import static org.junit.Assert.*;

public class RecoveryDelayTest {
    @Test public void beeepsChecksSoonerOnlyAfterFailure() {
        assertEquals(15000,RecoveryDelay.monitorMs(true,0));
        assertEquals(2000,RecoveryDelay.monitorMs(true,1));
        assertEquals(30000,RecoveryDelay.monitorMs(false,1));
        assertEquals(500,RecoveryDelay.retryMs(true,0));
        assertEquals(2000,RecoveryDelay.retryMs(false,0));
        assertEquals(30000,RecoveryDelay.retryMs(true,4));
    }
    @Test public void normalWaitUsesDeadlineAndShortLastSlice() throws Exception {
        AtomicLong now = new AtomicLong(7000);
        assertTrue(RecoveryDelay.await(5050, () -> true, now::get, ms -> {
            assertTrue(ms > 0 && ms <= 100);
            now.addAndGet(ms);
        }));
        assertEquals(12050, now.get());
    }

    @Test public void longSleepDoesNotAddRemainingBackoffAfterResume() throws Exception {
        AtomicLong now = new AtomicLong();
        AtomicInteger calls = new AtomicInteger();
        assertTrue(RecoveryDelay.await(5000, () -> true, now::get, ms -> {
            assertEquals(1, calls.incrementAndGet());
            now.addAndGet(150_000);
        }));
        assertEquals(1, calls.get());
    }

    @Test public void cancellationDuringSleepTakesPriorityOverExpiredDeadline() throws Exception {
        AtomicLong now = new AtomicLong();
        assertFalse(RecoveryDelay.await(2000, () -> now.get() == 0, now::get, ms -> now.set(3000)));
    }

    @Test(expected=InterruptedException.class)
    public void interruptedWorkerDoesNotRetry() throws Exception {
        RecoveryDelay.await(2000, () -> true, () -> 0, ms -> { throw new InterruptedException(); });
    }
}
