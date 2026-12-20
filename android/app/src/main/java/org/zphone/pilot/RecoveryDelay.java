package org.zphone.pilot;

import java.util.function.BooleanSupplier;
import java.util.function.LongSupplier;

final class RecoveryDelay {
    private static final int[] STANDARD = {2000,5000,10000,20000,30000};
    private static final int[] BEEEPS = {500,1500,4000,10000,30000};

    static int retryMs(boolean beeeps,int attempt) {
        return (beeeps ? BEEEPS : STANDARD)[attempt];
    }

    static int monitorMs(boolean beeeps,int failures) {
        if (!beeeps) return 30000;
        return failures == 0 ? 15000 : 2000;
    }

    interface Sleep { void forMillis(long ms) throws InterruptedException; }

    // Thread.sleep counts awake time. Recheck an elapsed-realtime deadline after every wake.
    static boolean await(int delayMs, BooleanSupplier valid, LongSupplier elapsed, Sleep sleep)
            throws InterruptedException {
        long deadline = elapsed.getAsLong() + delayMs;
        while (valid.getAsBoolean()) {
            long remaining = deadline - elapsed.getAsLong();
            if (remaining <= 0) return true;
            sleep.forMillis(Math.min(remaining, 100L));
        }
        return false;
    }
}
