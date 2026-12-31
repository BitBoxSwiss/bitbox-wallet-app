// SPDX-License-Identifier: Apache-2.0

package ch.shiftcrypto.bitboxapp;

import static org.junit.Assert.assertArrayEquals;
import static org.junit.Assert.assertEquals;
import static org.junit.Assert.assertFalse;
import static org.junit.Assert.assertNotEquals;
import static org.junit.Assert.assertNotNull;
import static org.junit.Assert.assertTrue;
import static org.junit.Assert.fail;
import static org.robolectric.Shadows.shadowOf;

import android.app.Activity;
import android.app.Application;
import android.content.ActivityNotFoundException;
import android.content.Intent;
import android.net.Uri;
import android.os.Bundle;
import android.os.Looper;
import android.webkit.MimeTypeMap;

import androidx.activity.ComponentActivity;

import org.junit.After;
import org.junit.Before;
import org.junit.Test;
import org.junit.runner.RunWith;
import org.robolectric.Robolectric;
import org.robolectric.RobolectricTestRunner;
import org.robolectric.android.controller.ActivityController;
import org.robolectric.annotation.Config;
import org.robolectric.shadows.ShadowPausedLooper;

import java.io.ByteArrayOutputStream;
import java.io.File;
import java.io.IOException;
import java.io.OutputStream;
import java.nio.charset.StandardCharsets;
import java.nio.file.Files;
import java.util.concurrent.ExecutionException;
import java.util.concurrent.FutureTask;
import java.util.concurrent.TimeUnit;

import mobileserver.GoWriteCloserInterface;

@RunWith(RobolectricTestRunner.class)
@Config(sdk = {24, 35}, application = Application.class)
public class FileSaveHelperTest {
    private static final String PDF = "2026-01-02-at-03-04-05-balance-statement.pdf";
    private static final Uri DESTINATION = Uri.parse("content://documents/report");
    private ActivityController<TestActivity> controller;
    private TestActivity activity;
    private GoViewModel model;
    private Thread worker;

    public static class TestActivity extends ComponentActivity {
        Intent picker;
        int requestCode;
        boolean failLaunch;

        @Override
        public void startActivityForResult(Intent intent, int code, Bundle options) {
            picker = intent;
            requestCode = code;
            if (failLaunch) {
                throw new ActivityNotFoundException();
            }
        }

        void respond(int result, Uri uri) {
            getActivityResultRegistry().dispatchResult(requestCode, result, new Intent().setData(uri));
        }
    }

    @Before
    public void setUp() {
        attach(Robolectric.buildActivity(TestActivity.class).setup());
        shadowOf(MimeTypeMap.getSingleton()).addExtensionMimeTypeMapping("pdf", "application/pdf");
        shadowOf(MimeTypeMap.getSingleton()).addExtensionMimeTypeMapping("csv", "text/csv");
    }

    private void attach(ActivityController<TestActivity> next) {
        controller = next;
        activity = controller.get();
        model = new GoViewModel(activity.getApplication());
        model.setFileSaveHelper(new FileSaveHelper(activity));
    }

    @After
    public void tearDown() {
        if (!activity.isDestroyed()) {
            controller.pause().stop().destroy();
        }
    }

    // Exercise the same worker-thread open/write/close sequence as the Go exporter.
    private FutureTask<Boolean> start(String name, String contents) {
        activity.picker = null;
        FutureTask<Boolean> task = new FutureTask<>(() -> {
            GoWriteCloserInterface doc = model.getGoEnvironment().createDocument(name);
            if (doc == null) {
                return false;
            }
            try {
                byte[] bytes = contents.getBytes(StandardCharsets.UTF_8);
                assertEquals(bytes.length, doc.write(bytes));
            } finally {
                doc.close();
            }
            return true;
        });
        worker = new Thread(task);
        worker.start();
        ShadowPausedLooper main = (ShadowPausedLooper) shadowOf(Looper.getMainLooper());
        for (int i = 0; i < 100 && activity.picker == null && !task.isDone(); i++) {
            main.poll(50);
            main.idle();
        }
        assertTrue(activity.picker != null || task.isDone());
        return task;
    }

    private static void expectFailure(FutureTask<Boolean> task) throws Exception {
        try {
            task.get(5, TimeUnit.SECONDS);
            fail("Expected save to fail");
        } catch (ExecutionException e) {
            assertTrue(e.getCause().toString(), e.getCause() instanceof IOException);
        }
    }

    // Even a cancelled result carrying a URI must leave both the provider and external storage untouched.
    @Test
    public void cancellingPdfCreatesNoCopy() throws Exception {
        File external = activity.getExternalFilesDir(null);
        File unrelated = new File(external, "keep.txt");
        Files.write(unrelated.toPath(), new byte[]{42});
        shadowOf(activity.getContentResolver()).registerOutputStreamSupplier(DESTINATION, () -> {
            throw new AssertionError("Cancelled document opened");
        });
        FutureTask<Boolean> task = start(PDF, "%PDF-private");
        assertEquals(Intent.ACTION_CREATE_DOCUMENT, activity.picker.getAction());
        assertTrue(activity.picker.hasCategory(Intent.CATEGORY_OPENABLE));
        assertEquals(PDF, activity.picker.getStringExtra(Intent.EXTRA_TITLE));
        assertEquals("application/pdf", activity.picker.getType());
        assertArrayEquals(new File[]{unrelated}, external.listFiles());
        activity.respond(Activity.RESULT_CANCELED, DESTINATION);
        assertFalse(task.get(5, TimeUnit.SECONDS));
        assertArrayEquals(new File[]{unrelated}, external.listFiles());
        assertArrayEquals(new byte[]{42}, Files.readAllBytes(unrelated.toPath()));
    }

    // A user document can have the exact suggested name. Repeating an export must preserve its contents.
    @Test
    public void repeatedNamesWriteOnlyToConfirmedDocuments() throws Exception {
        File saved = new File(activity.getExternalFilesDir(null), PDF);
        shadowOf(activity.getContentResolver()).registerOutputStreamSupplier(DESTINATION, () -> {
            try {
                return Files.newOutputStream(saved.toPath());
            } catch (IOException e) {
                throw new AssertionError(e);
            }
        });
        FutureTask<Boolean> first = start(PDF, "%PDF-first");
        assertFalse(saved.exists());
        activity.respond(Activity.RESULT_OK, DESTINATION);
        assertTrue(first.get(5, TimeUnit.SECONDS));
        byte[] expected = "%PDF-first".getBytes(StandardCharsets.UTF_8);
        assertArrayEquals(expected, Files.readAllBytes(saved.toPath()));

        ByteArrayOutputStream second = new ByteArrayOutputStream();
        Uri other = Uri.parse("content://documents/another");
        shadowOf(activity.getContentResolver()).registerOutputStream(other, second);
        FutureTask<Boolean> next = start(PDF, "%PDF-second");
        assertEquals(PDF, activity.picker.getStringExtra(Intent.EXTRA_TITLE));
        activity.respond(Activity.RESULT_OK, other);
        assertTrue(next.get(5, TimeUnit.SECONDS));
        assertArrayEquals("%PDF-second".getBytes(StandardCharsets.UTF_8), second.toByteArray());
        controller.pause().stop().destroy();
        assertArrayEquals(expected, Files.readAllBytes(saved.toPath()));
    }

    // A late result from an interrupted picker cannot redirect the next export to the old URI.
    @Test
    public void interruptedPickerCannotClaimNextSave() throws Exception {
        ByteArrayOutputStream stale = new ByteArrayOutputStream();
        shadowOf(activity.getContentResolver()).registerOutputStream(DESTINATION, stale);
        FutureTask<Boolean> first = start("history.csv", "first");
        assertEquals("text/csv", activity.picker.getType());
        int oldCode = activity.requestCode;
        worker.interrupt();
        expectFailure(first);

        FutureTask<Boolean> next = start("history.csv", "second");
        assertNotEquals(oldCode, activity.requestCode);
        activity.getActivityResultRegistry().dispatchResult(oldCode, Activity.RESULT_OK,
                new Intent().setData(DESTINATION));
        activity.respond(Activity.RESULT_CANCELED, null);
        assertFalse(next.get(5, TimeUnit.SECONDS));
        assertEquals(0, stale.size());
        assertFalse(new File(activity.getExternalFilesDir(null), "history.csv").exists());
    }

    // Restoring Android's saved request codes must not revive an abandoned save or delete
    // an external file that could be a user's only copy of an earlier export.
    @Test
    public void restoredActivityIgnoresAbandonedPickerAndPreservesLegacyFile() throws Exception {
        File legacy = new File(activity.getExternalFilesDir(null), PDF);
        Files.write(legacy.toPath(), new byte[]{1, 2, 3});
        FutureTask<Boolean> abandoned = start(PDF, "%PDF-abandoned");
        int oldCode = activity.requestCode;
        Bundle state = new Bundle();
        controller.pause().saveInstanceState(state).stop().destroy();
        expectFailure(abandoned);

        attach(Robolectric.buildActivity(TestActivity.class).setup(state));
        FutureTask<Boolean> current = start(PDF, "%PDF-current");
        assertNotEquals(oldCode, activity.requestCode);
        activity.getActivityResultRegistry().dispatchResult(oldCode, Activity.RESULT_OK,
                new Intent().setData(DESTINATION));
        activity.respond(Activity.RESULT_CANCELED, null);
        assertFalse(current.get(5, TimeUnit.SECONDS));
        assertArrayEquals(new byte[]{1, 2, 3}, Files.readAllBytes(legacy.toPath()));
    }

    // A picker result must not turn an arbitrary local path into a writable document.
    @Test
    public void rejectsFileUriWithoutModifyingFile() throws Exception {
        File unrelated = new File(activity.getFilesDir(), "keep.txt");
        Files.write(unrelated.toPath(), new byte[]{42});
        FutureTask<Boolean> task = start("notes.jsonl", "notes");
        activity.respond(Activity.RESULT_OK, Uri.fromFile(unrelated));
        expectFailure(task);
        assertArrayEquals(new byte[]{42}, Files.readAllBytes(unrelated.toPath()));
    }

    // Launch, open, write and close failures must all release the request for another save.
    @Test
    public void failuresCloseTheStreamAndAllowRetry() throws Exception {
        activity.failLaunch = true;
        expectFailure(start("notes.jsonl", "notes"));
        assertEquals("application/octet-stream", activity.picker.getType());
        activity.failLaunch = false;

        FutureTask<Boolean> unavailable = start("log.txt", "log");
        activity.respond(Activity.RESULT_OK, DESTINATION);
        expectFailure(unavailable);

        class BrokenStream extends OutputStream {
            boolean closed;

            @Override
            public void write(int value) throws IOException {
                throw new IOException("Provider write failed");
            }

            @Override
            public void close() {
                closed = true;
            }
        }
        BrokenStream broken = new BrokenStream();
        shadowOf(activity.getContentResolver()).registerOutputStream(DESTINATION, broken);
        FutureTask<Boolean> write = start("log.txt", "log");
        activity.respond(Activity.RESULT_OK, DESTINATION);
        expectFailure(write);
        assertTrue(broken.closed);

        shadowOf(activity.getContentResolver()).registerOutputStream(DESTINATION, new ByteArrayOutputStream() {
            @Override
            public void close() throws IOException {
                throw new IOException("Provider close failed");
            }
        });
        FutureTask<Boolean> close = start("log.txt", "log");
        activity.respond(Activity.RESULT_OK, DESTINATION);
        expectFailure(close);

        FutureTask<Boolean> retry = start("log.txt", "retry");
        activity.respond(Activity.RESULT_CANCELED, null);
        assertFalse(retry.get(5, TimeUnit.SECONDS));
        assertFalse(new File(activity.getExternalFilesDir(null), "log.txt").exists());
    }

    // Reject overlapping requests without displacing the active picker. Teardown must unblock its worker.
    @Test
    public void destroyingActivityReleasesPendingExport() throws Exception {
        FutureTask<Boolean> pending = start(PDF, "%PDF-private");
        assertNotNull(activity.picker);
        expectFailure(start(PDF, "%PDF-other"));
        assertFalse(pending.isDone());
        controller.pause().stop().destroy();
        expectFailure(pending);
        assertFalse(new File(activity.getExternalFilesDir(null), PDF).exists());
    }
}
