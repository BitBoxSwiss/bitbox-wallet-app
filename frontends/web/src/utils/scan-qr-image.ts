// SPDX-License-Identifier: Apache-2.0

import QrScanner from 'qr-scanner';

const MAX_IMAGE_DIMENSION = 2000;

const scanWithWorker = async (
  image: HTMLImageElement,
  scanRegion: QrScanner.ScanRegion,
  worker: Worker,
): Promise<QrScanner.ScanResult> => {
  try {
    worker.postMessage({ type: 'inversionMode', data: 'both' });
    return await QrScanner.scanImage(image, { scanRegion, qrEngine: worker, returnDetailedScanResult: true });
  } finally {
    worker.terminate();
  }
};

export const scanQRImage = async (file: File): Promise<QrScanner.ScanResult> => {
  const imageURL = URL.createObjectURL(file);
  try {
    const image = new Image();
    image.src = imageURL;
    await image.decode();
    const { naturalWidth: width, naturalHeight: height } = image;
    const scale = Math.min(1, MAX_IMAGE_DIMENSION / Math.max(width, height));
    // Bound the canvas and worker buffer while preserving the whole image and its aspect ratio.
    const scanRegion: QrScanner.ScanRegion = {
      width,
      height,
      downScaledWidth: Math.max(1, Math.round(width * scale)),
      downScaledHeight: Math.max(1, Math.round(height * scale)),
    };
    const qrEngine = await QrScanner.createQrEngine();
    if (qrEngine instanceof Worker) {
      return await scanWithWorker(image, scanRegion, qrEngine);
    }
    try {
      return await QrScanner.scanImage(image, { scanRegion, qrEngine, returnDetailedScanResult: true });
    } catch {
      // Android's native decoder can miss QR codes with a logo in the center.
      const { createWorker } = await import('qr-scanner/qr-scanner-worker.min.js');
      return await scanWithWorker(image, scanRegion, createWorker());
    }
  } finally {
    URL.revokeObjectURL(imageURL);
  }
};
