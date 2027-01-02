// SPDX-License-Identifier: Apache-2.0

package ch.shiftcrypto.bitboxapp;

import static org.junit.Assert.assertEquals;

import android.app.Application;
import android.content.res.Resources;
import android.content.res.TypedArray;
import android.os.Build;

import org.junit.Test;
import org.junit.runner.RunWith;
import org.robolectric.RobolectricTestRunner;
import org.robolectric.RuntimeEnvironment;
import org.robolectric.annotation.Config;

@RunWith(RobolectricTestRunner.class)
@Config(sdk = {24, 27, 35}, application = Application.class)
public class SystemBarThemeTest {
    // The day theme requests dark controls and only sets the navigation flag from API 27.
    @Test
    @Config(qualifiers = "notnight")
    public void lightSystemBars() {
        assertSystemBars(true);
    }

    // The night theme keeps light controls, including when the API 27 style applies.
    @Test
    @Config(qualifiers = "night")
    public void darkSystemBars() {
        assertSystemBars(false);
    }

    private void assertSystemBars(boolean light) {
        Resources.Theme theme = RuntimeEnvironment.getApplication().getResources().newTheme();
        theme.applyStyle(R.style.AppTheme, true);
        TypedArray flags = theme.obtainStyledAttributes(new int[] {
            android.R.attr.windowLightStatusBar, android.R.attr.windowLightNavigationBar
        });
        try {
            assertEquals(light, flags.getBoolean(0, !light));
            assertEquals(Build.VERSION.SDK_INT >= Build.VERSION_CODES.O_MR1, flags.hasValue(1));
            if (flags.hasValue(1)) {
                assertEquals(light, flags.getBoolean(1, !light));
            }
        } finally {
            flags.recycle();
        }
    }
}
