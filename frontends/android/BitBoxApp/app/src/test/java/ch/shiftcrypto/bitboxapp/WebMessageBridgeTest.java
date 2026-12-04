// SPDX-License-Identifier: Apache-2.0

package ch.shiftcrypto.bitboxapp;

import static org.junit.Assert.assertFalse;
import static org.junit.Assert.assertTrue;

import org.junit.Test;

public class WebMessageBridgeTest {
    // Web requests must stay in the positive namespace so they cannot impersonate native requests.
    @Test
    public void acceptsOnlyPositiveWebQueryIDs() {
        assertTrue(WebMessageBridge.isWebQueryID(1));
        assertTrue(WebMessageBridge.isWebQueryID(Integer.MAX_VALUE));
        assertFalse(WebMessageBridge.isWebQueryID(0));
        assertFalse(WebMessageBridge.isWebQueryID(-1));
        assertFalse(WebMessageBridge.isWebQueryID(Integer.MIN_VALUE));
    }
}
