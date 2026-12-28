package ch.shiftcrypto.bitboxapp;

import android.app.Activity;
import android.content.ContentResolver;
import android.content.Intent;
import android.net.Uri;
import android.os.Looper;

import androidx.activity.ComponentActivity;
import androidx.activity.result.ActivityResultLauncher;
import androidx.activity.result.contract.ActivityResultContracts;
import androidx.annotation.NonNull;
import androidx.lifecycle.DefaultLifecycleObserver;
import androidx.lifecycle.LifecycleOwner;

import java.io.File;
import java.io.IOException;
import java.io.OutputStream;
import java.util.UUID;
import java.util.concurrent.CompletableFuture;
import java.util.concurrent.ExecutionException;

import mobileserver.GoWriteCloserInterface;

public class FileSaveHelper {
    private final ComponentActivity activity;
    // Accessed only on the main thread.
    private CompletableFuture<Uri> pendingSave;
    private ActivityResultLauncher<Intent> launcher;

    public FileSaveHelper(ComponentActivity activity) {
        this.activity = activity;
        activity.getLifecycle().addObserver(new DefaultLifecycleObserver() {
            @Override
            public void onDestroy(@NonNull LifecycleOwner owner) {
                if (pendingSave != null) {
                    pendingSave.completeExceptionally(new IOException("Activity closed before saving the file"));
                    release(pendingSave);
                }
            }
        });
    }

    // Called from a backend worker. A null result means the user cancelled the picker.
    public GoWriteCloserInterface createDocument(String suggestedName) throws IOException {
        if (Looper.myLooper() == Looper.getMainLooper()) {
            throw new IllegalStateException("File saving must run off the main thread");
        }
        String name = new File(suggestedName).getName();
        Intent intent = new Intent(Intent.ACTION_CREATE_DOCUMENT);
        intent.addCategory(Intent.CATEGORY_OPENABLE);
        intent.setType(Util.getMimeTypeOrDefault(name));
        intent.putExtra(Intent.EXTRA_TITLE, name);

        CompletableFuture<Uri> result = new CompletableFuture<>();
        activity.runOnUiThread(() -> launch(intent, result));
        OutputStream stream = null;
        try {
            Uri uri = result.get();
            if (uri == null) {
                return null;
            }
            if (!ContentResolver.SCHEME_CONTENT.equals(uri.getScheme())) {
                throw new IOException("Invalid document URI");
            }
            stream = activity.getContentResolver().openOutputStream(uri, "w");
            if (stream == null) {
                throw new IOException("Unable to open output stream");
            }
            return document(stream, result);
        } catch (InterruptedException e) {
            result.cancel(false);
            Thread.currentThread().interrupt();
            throw new IOException("File saving interrupted", e);
        } catch (ExecutionException e) {
            throw new IOException(e.getCause().getMessage(), e.getCause());
        } finally {
            if (stream == null) {
                activity.runOnUiThread(() -> release(result));
            }
        }
    }

    private void launch(Intent intent, CompletableFuture<Uri> result) {
        if (result.isCancelled()) {
            return;
        }
        if (activity.isDestroyed()) {
            result.completeExceptionally(new IOException("Activity closed before saving the file"));
        } else if (pendingSave != null) {
            result.completeExceptionally(new IOException("Save request already in progress"));
        } else {
            pendingSave = result;
            try {
                // A late picker result after interruption or process recreation must never
                // select a destination for another export, even one with the same name.
                launcher = activity.getActivityResultRegistry().register(
                        "export-" + UUID.randomUUID(),
                        new ActivityResultContracts.StartActivityForResult(),
                        response -> {
                            Intent data = response.getData();
                            result.complete(response.getResultCode() == Activity.RESULT_OK && data != null
                                    ? data.getData() : null);
                        });
                launcher.launch(intent);
            } catch (RuntimeException e) {
                result.completeExceptionally(e);
            }
        }
    }

    private void release(CompletableFuture<Uri> result) {
        if (pendingSave == result) {
            pendingSave = null;
            if (launcher != null) {
                launcher.unregister();
                launcher = null;
            }
        }
    }

    private GoWriteCloserInterface document(OutputStream stream, CompletableFuture<Uri> result) {
        return new GoWriteCloserInterface() {
            @Override
            public long write(byte[] data) throws IOException {
                stream.write(data);
                return data.length;
            }

            @Override
            public void close() throws IOException {
                try (OutputStream out = stream) {
                    out.flush();
                } finally {
                    activity.runOnUiThread(() -> release(result));
                }
            }
        };
    }
}
