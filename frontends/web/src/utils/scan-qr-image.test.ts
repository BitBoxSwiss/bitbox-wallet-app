// SPDX-License-Identifier: Apache-2.0

import { beforeEach, expect, it, vi } from 'vitest';
import QrScanner from 'qr-scanner';
import { createWorker } from 'qr-scanner/qr-scanner-worker.min.js';
import { scanQRImage } from './scan-qr-image';

const scanImage = vi.hoisted(() => vi.fn<() => Promise<QrScanner.ScanResult>>());
vi.mock('qr-scanner', () => ({ default: { scanImage } }));
vi.mock('qr-scanner/qr-scanner-worker.min.js', () => ({ createWorker: vi.fn() }));

const file = new File(['image'], 'qr.png', { type: 'image/png' });
const result = { data: 'bitcoin:address?amount=0.1', cornerPoints: [] };
const worker = { postMessage: vi.fn(), terminate: vi.fn() };

beforeEach(() => {
  vi.resetAllMocks();
  vi.mocked(createWorker).mockReturnValue(worker as unknown as Worker);
});

// A successful native decode must not start a second decoder or alter the payment payload.
it('returns the first successful result without a fallback', async () => {
  scanImage.mockResolvedValue(result);
  await expect(scanQRImage(file)).resolves.toEqual(result);
  expect(createWorker).not.toHaveBeenCalled();
});

// Native barcode detection can reject a valid image; the worker retries the same image and is released.
it('falls back to the bundled decoder when native detection fails', async () => {
  scanImage.mockRejectedValueOnce('No QR code found').mockResolvedValueOnce(result);
  await expect(scanQRImage(file)).resolves.toEqual(result);
  expect(QrScanner.scanImage).toHaveBeenLastCalledWith(file, { qrEngine: worker, returnDetailedScanResult: true });
  expect(worker.postMessage).toHaveBeenCalledWith({ type: 'inversionMode', data: 'both' });
  expect(worker.terminate).toHaveBeenCalledOnce();
});

// Unreadable images still reach the recoverable error UI, without leaving a decoder running.
it('releases the worker and rejects if neither decoder can read the image', async () => {
  scanImage.mockRejectedValue('No QR code found');
  await expect(scanQRImage(file)).rejects.toBe('No QR code found');
  expect(worker.terminate).toHaveBeenCalledOnce();
});
