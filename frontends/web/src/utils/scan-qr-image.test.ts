// SPDX-License-Identifier: Apache-2.0

import { afterEach, beforeEach, expect, it, vi } from 'vitest';
import QrScanner from 'qr-scanner';
import { createWorker } from 'qr-scanner/qr-scanner-worker.min.js';
import { scanQRImage } from './scan-qr-image';

const scanImage = vi.hoisted(() => vi.fn<() => Promise<QrScanner.ScanResult>>());
vi.mock('qr-scanner', () => ({ default: { scanImage, createQrEngine: vi.fn() } }));
vi.mock('qr-scanner/qr-scanner-worker.min.js', () => ({ createWorker: vi.fn() }));

const file = new File(['image'], 'qr.png', { type: 'image/png' });
const result = { data: 'bitcoin:address?amount=0.1', cornerPoints: [] };
class MockWorker {
  postMessage = vi.fn();
  terminate = vi.fn();
}

const worker = new MockWorker();
const nativeDecoder = { detect: vi.fn() };
const image = { src: '', naturalWidth: 640, naturalHeight: 480, decode: vi.fn() };
const smallScanRegion = { width: 640, height: 480, downScaledWidth: 640, downScaledHeight: 480 };
const createObjectURL = vi.fn();
const revokeObjectURL = vi.fn();

beforeEach(() => {
  vi.resetAllMocks();
  Object.assign(image, { src: '', naturalWidth: 640, naturalHeight: 480 });
  image.decode.mockResolvedValue(undefined);
  createObjectURL.mockReturnValue('blob:qr-image');
  vi.stubGlobal('Image', vi.fn(function() {
    return image;
  }));
  vi.stubGlobal('URL', class extends URL {
    static createObjectURL = createObjectURL;
    static revokeObjectURL = revokeObjectURL;
  });
  vi.stubGlobal('Worker', MockWorker);
  vi.mocked(QrScanner.createQrEngine).mockResolvedValue(nativeDecoder);
  vi.mocked(createWorker).mockReturnValue(worker as unknown as Worker);
});

afterEach(() => vi.unstubAllGlobals());

// Small images retain their resolution and a successful native decode does not start another decoder.
it('returns the first successful result without a fallback', async () => {
  scanImage.mockResolvedValue(result);
  await expect(scanQRImage(file)).resolves.toEqual(result);
  expect(scanImage).toHaveBeenCalledExactlyOnceWith(image, {
    scanRegion: smallScanRegion, qrEngine: nativeDecoder, returnDetailedScanResult: true,
  });
  expect(createObjectURL).toHaveBeenCalledWith(file);
  expect(revokeObjectURL).toHaveBeenCalledWith('blob:qr-image');
  expect(createWorker).not.toHaveBeenCalled();
});

// Native barcode detection can reject a valid image; the worker retries the same image and is released.
it('falls back to the bundled decoder when native detection fails', async () => {
  scanImage.mockRejectedValueOnce('No QR code found').mockResolvedValueOnce(result);
  await expect(scanQRImage(file)).resolves.toEqual(result);
  expect(scanImage).toHaveBeenCalledTimes(2);
  expect(QrScanner.scanImage).toHaveBeenLastCalledWith(image, {
    scanRegion: smallScanRegion, qrEngine: worker, returnDetailedScanResult: true,
  });
  expect(worker.postMessage).toHaveBeenCalledWith({ type: 'inversionMode', data: 'both' });
  expect(worker.terminate).toHaveBeenCalledOnce();
});

// Platforms without a native decoder scan normal and inverted codes with one worker and release it.
it('uses and releases the initial worker when native detection is unavailable', async () => {
  vi.mocked(QrScanner.createQrEngine).mockResolvedValue(worker as unknown as Worker);
  scanImage.mockResolvedValue(result);
  await expect(scanQRImage(file)).resolves.toEqual(result);
  expect(scanImage).toHaveBeenCalledExactlyOnceWith(image, {
    scanRegion: smallScanRegion, qrEngine: worker, returnDetailedScanResult: true,
  });
  expect(worker.postMessage).toHaveBeenCalledWith({ type: 'inversionMode', data: 'both' });
  expect(createWorker).not.toHaveBeenCalled();
  expect(worker.terminate).toHaveBeenCalledOnce();
});

// Retrying an unsuccessful worker scan would decode the same large image twice without a different engine.
it('does not retry when the initial worker cannot decode the image', async () => {
  vi.mocked(QrScanner.createQrEngine).mockResolvedValue(worker as unknown as Worker);
  scanImage.mockRejectedValue('No QR code found');
  await expect(scanQRImage(file)).rejects.toBe('No QR code found');
  expect(scanImage).toHaveBeenCalledOnce();
  expect(createWorker).not.toHaveBeenCalled();
  expect(worker.terminate).toHaveBeenCalledOnce();
});

// Unreadable images still reach the recoverable error UI, without leaving a decoder running.
it('releases the worker and rejects if neither decoder can read the image', async () => {
  scanImage.mockRejectedValue('No QR code found');
  await expect(scanQRImage(file)).rejects.toBe('No QR code found');
  expect(worker.terminate).toHaveBeenCalledOnce();
  expect(revokeObjectURL).toHaveBeenCalledWith('blob:qr-image');
});

// Large portrait, landscape and square photos must use a bounded canvas without cropping or distortion.
it.each([
  [8000, 6000, 2000, 1500],
  [6000, 8000, 1500, 2000],
  [8000, 8000, 2000, 2000],
  [8000, 1, 2000, 1],
])('bounds the decoder canvas for a %i × %i image', async (width, height, downScaledWidth, downScaledHeight) => {
  Object.assign(image, { naturalWidth: width, naturalHeight: height });
  vi.mocked(QrScanner.createQrEngine).mockResolvedValue(worker as unknown as Worker);
  scanImage.mockResolvedValue(result);
  await expect(scanQRImage(file)).resolves.toEqual(result);
  expect(scanImage).toHaveBeenCalledExactlyOnceWith(image, {
    scanRegion: { width, height, downScaledWidth, downScaledHeight },
    qrEngine: worker,
    returnDetailedScanResult: true,
  });
});

// Falling back from native detection must reuse the loaded image and preserve its decoder size limit.
it('keeps large images bounded through native-to-worker fallback', async () => {
  Object.assign(image, { naturalWidth: 8000, naturalHeight: 6000 });
  scanImage.mockRejectedValueOnce('No QR code found').mockResolvedValueOnce(result);
  await expect(scanQRImage(file)).resolves.toEqual(result);
  const scanRegion = { width: 8000, height: 6000, downScaledWidth: 2000, downScaledHeight: 1500 };
  expect(scanImage).toHaveBeenNthCalledWith(1, image, { scanRegion, qrEngine: nativeDecoder, returnDetailedScanResult: true });
  expect(scanImage).toHaveBeenNthCalledWith(2, image, { scanRegion, qrEngine: worker, returnDetailedScanResult: true });
  expect(image.decode).toHaveBeenCalledOnce();
  expect(worker.terminate).toHaveBeenCalledOnce();
  expect(revokeObjectURL).toHaveBeenCalledOnce();
});

// Corrupt image files must release their blob URL without allocating a decoder.
it('cleans up when the image cannot be loaded', async () => {
  image.decode.mockRejectedValue(new Error('Invalid image'));
  await expect(scanQRImage(file)).rejects.toThrow('Invalid image');
  expect(QrScanner.createQrEngine).not.toHaveBeenCalled();
  expect(scanImage).not.toHaveBeenCalled();
  expect(revokeObjectURL).toHaveBeenCalledWith('blob:qr-image');
});
