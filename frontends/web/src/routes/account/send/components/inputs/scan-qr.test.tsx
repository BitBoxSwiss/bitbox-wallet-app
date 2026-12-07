// SPDX-License-Identifier: Apache-2.0

import '@/../__mocks__/i18n';
import { act, fireEvent, render, screen } from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import QrScanner from 'qr-scanner';
import { useQRScanner } from '@/hooks/qrcodescanner';
import { BackButtonProvider } from '@/contexts/BackButtonContext';
import { triggerLongHapticFeedback } from '@/api/mobile';
import { ScanQR } from './scan-qr';

const scanImage = vi.hoisted(() => vi.fn<() => Promise<QrScanner.ScanResult>>());
vi.mock('qr-scanner', () => ({ default: { scanImage } }));
vi.mock('@/hooks/qrcodescanner');
vi.mock('@/api/mobile');

const onResult = vi.fn();
const onClose = vi.fn();
const image = new File(['image'], 'invoice.png', { type: 'image/png' });
const result = { data: 'lightning:invoice', cornerPoints: [] };

const renderScanner = () => render(
  <BackButtonProvider>
    <ScanQR instruction="Scan a QR code" onResult={onResult} onClose={onClose} />
  </BackButtonProvider>
);

const chooseImage = async (file: File | undefined = image) => {
  await act(async () => {
    fireEvent.change(screen.getByLabelText('send.scanQRChooseFromGallery', { selector: 'input' }), {
      target: { files: file ? [file] : [] },
    });
  });
};

describe('QR gallery scanner', () => {
  beforeEach(() => {
    vi.useFakeTimers();
    vi.resetAllMocks();
    vi.mocked(useQRScanner).mockReturnValue({
      initErrorMessage: 'Camera not found', hasFlash: false, isFlashOn: false, toggleFlash: vi.fn(),
    });
    scanImage.mockResolvedValue(result);
  });

  afterEach(() => vi.useRealTimers());

  // Gallery scanning does not depend on a camera or flash and uses the existing result/close flow.
  it('reads a selected image when no camera is available', async () => {
    renderScanner();
    const input = screen.getByLabelText('send.scanQRChooseFromGallery', { selector: 'input' });
    const openPicker = vi.spyOn(input, 'click');
    fireEvent.click(screen.getByRole('button', { name: 'send.scanQRChooseFromGallery' }));
    expect(openPicker).toHaveBeenCalledOnce();
    expect(input).toHaveAttribute('accept', 'image/*');
    expect(input).not.toHaveAttribute('capture');
    await chooseImage();
    expect(QrScanner.scanImage).toHaveBeenCalledWith(image, { returnDetailedScanResult: true });
    expect(onResult).toHaveBeenCalledWith(result.data, expect.any(Function));
    expect(triggerLongHapticFeedback).toHaveBeenCalledOnce();
    await act(() => vi.advanceTimersByTimeAsync(300));
    expect(onClose).toHaveBeenCalledOnce();
  });

  // An unreadable image keeps the scanner usable and allows selecting the same file again.
  it('shows a recoverable image error and retries', async () => {
    scanImage.mockRejectedValueOnce('No QR code found');
    renderScanner();
    await chooseImage();
    expect(screen.getByRole('alert')).toHaveTextContent('send.scanQRImageError');
    expect(onResult).not.toHaveBeenCalled();
    expect(onClose).not.toHaveBeenCalled();
    expect(screen.getByRole('button', { name: 'send.scanQRChooseFromGallery' })).toBeEnabled();
    expect(screen.getByLabelText('send.scanQRChooseFromGallery', { selector: 'input' })).toHaveValue('');
    await chooseImage();
    expect(screen.queryByRole('alert')).not.toBeInTheDocument();
    expect(onResult).toHaveBeenCalledOnce();
  });

  // Rejected payment data can be explicitly reselected without live-camera duplicate suppression.
  it('allows retrying a rejected gallery result', async () => {
    onResult.mockResolvedValue(false);
    renderScanner();
    await chooseImage();
    await chooseImage();
    expect(onResult).toHaveBeenCalledTimes(2);
    expect(onClose).not.toHaveBeenCalled();
    expect(triggerLongHapticFeedback).not.toHaveBeenCalled();
  });

  // Camera callbacks cannot submit a different payment while an image is being decoded.
  it('ignores camera results during image decoding', async () => {
    const decode = Promise.withResolvers<QrScanner.ScanResult>();
    scanImage.mockReturnValue(decode.promise);
    renderScanner();
    await chooseImage();
    expect(screen.getByRole('button', { name: 'send.scanQRChooseFromGallery' })).toBeDisabled();
    await act(async () => {
      vi.mocked(useQRScanner).mock.lastCall?.[1].onResult({ ...result, data: 'another-invoice' });
    });
    expect(onResult).not.toHaveBeenCalled();
    await act(async () => decode.resolve(result));
    expect(onResult).toHaveBeenCalledExactlyOnceWith(result.data, expect.any(Function));
  });

  // A slow decoder must not deliver a payment after the scanner closes or unmounts.
  it.each(['close', 'unmount'])('ignores late image results after %s', async action => {
    const decode = Promise.withResolvers<QrScanner.ScanResult>();
    scanImage.mockReturnValue(decode.promise);
    const view = renderScanner();
    await chooseImage();
    if (action === 'close') {
      fireEvent.click(screen.getByRole('button', { name: 'generic.close' }));
    } else {
      view.unmount();
    }
    await act(async () => decode.resolve(result));
    expect(onResult).not.toHaveBeenCalled();
    expect(triggerLongHapticFeedback).not.toHaveBeenCalled();
  });

  // Cancelling the chooser produces no error and leaves live scanning available.
  it('continues camera scanning after an empty selection', async () => {
    renderScanner();
    await act(async () => {
      fireEvent.change(screen.getByLabelText('send.scanQRChooseFromGallery', { selector: 'input' }), {
        target: { files: [] },
      });
      vi.mocked(useQRScanner).mock.lastCall?.[1].onResult(result);
    });
    expect(QrScanner.scanImage).not.toHaveBeenCalled();
    expect(screen.queryByRole('alert')).not.toBeInTheDocument();
    expect(onResult).toHaveBeenCalledWith(result.data, expect.any(Function));
  });
});
