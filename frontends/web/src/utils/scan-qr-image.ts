// SPDX-License-Identifier: Apache-2.0

import QrScanner from 'qr-scanner';

export const scanQRImage = async (file: File): Promise<QrScanner.ScanResult> => {
  try {
    return await QrScanner.scanImage(file, { returnDetailedScanResult: true });
  } catch {
    // Android's native decoder can miss QR codes with a logo in the center.
    const { createWorker } = await import('qr-scanner/qr-scanner-worker.min.js');
    const worker = createWorker();
    try {
      worker.postMessage({ type: 'inversionMode', data: 'both' });
      return await QrScanner.scanImage(file, { qrEngine: worker, returnDetailedScanResult: true });
    } finally {
      worker.terminate();
    }
  }
};
