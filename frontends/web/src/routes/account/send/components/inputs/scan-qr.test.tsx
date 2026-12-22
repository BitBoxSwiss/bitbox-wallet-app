// SPDX-License-Identifier: Apache-2.0

import '@/../__mocks__/i18n';
import { act, fireEvent, render, screen } from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import type QrScanner from 'qr-scanner';
import { useQRScanner } from '@/hooks/qrcodescanner';
import { BackButtonProvider } from '@/contexts/BackButtonContext';
import { triggerLongHapticFeedback } from '@/api/mobile';
import { scanQRImage } from '@/utils/scan-qr-image';
import { ScanQR } from './scan-qr';

vi.mock('@/utils/scan-qr-image');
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
    vi.mocked(scanQRImage).mockResolvedValue(result);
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
    expect(scanQRImage).toHaveBeenCalledWith(image);
    expect(onResult).toHaveBeenCalledWith(result.data, expect.any(Function));
    expect(triggerLongHapticFeedback).toHaveBeenCalledOnce();
    await act(() => vi.advanceTimersByTimeAsync(300));
    expect(onClose).toHaveBeenCalledOnce();
  });

  // An unreadable image keeps the scanner usable and allows selecting the same file again.
  it('shows a recoverable image error and retries', async () => {
    vi.mocked(scanQRImage).mockRejectedValueOnce('No QR code found');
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

  // Opening the picker reserves the result for the selected image, even before decoding starts.
  it('ignores camera results while choosing an image', async () => {
    renderScanner();
    fireEvent.click(screen.getByRole('button', { name: 'send.scanQRChooseFromGallery' }));
    await act(async () => {
      vi.mocked(useQRScanner).mock.lastCall?.[1].onResult({ ...result, data: 'camera-invoice' });
    });
    expect(onResult).not.toHaveBeenCalled();
    expect(onClose).not.toHaveBeenCalled();
    await chooseImage();
    expect(onResult).toHaveBeenCalledExactlyOnceWith(result.data, expect.any(Function));
  });

  // Camera callbacks cannot submit a different payment while an image is being decoded.
  it('ignores camera results during image decoding', async () => {
    const decode = Promise.withResolvers<QrScanner.ScanResult>();
    vi.mocked(scanQRImage).mockReturnValue(decode.promise);
    renderScanner();
    fireEvent.click(screen.getByRole('button', { name: 'send.scanQRChooseFromGallery' }));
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
    vi.mocked(scanQRImage).mockReturnValue(decode.promise);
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

  // Native cancellation or an empty change event releases the picker without an error or a stuck camera.
  it.each(['cancel', 'empty selection'])('continues camera scanning after picker %s', async action => {
    renderScanner();
    fireEvent.click(screen.getByRole('button', { name: 'send.scanQRChooseFromGallery' }));
    await act(async () => {
      const input = screen.getByLabelText('send.scanQRChooseFromGallery', { selector: 'input' });
      if (action === 'cancel') {
        fireEvent(input, new Event('cancel', { bubbles: true }));
      } else {
        fireEvent.change(input, { target: { files: [] } });
      }
      vi.mocked(useQRScanner).mock.lastCall?.[1].onResult(result);
    });
    expect(scanQRImage).not.toHaveBeenCalled();
    expect(screen.queryByRole('alert')).not.toBeInTheDocument();
    expect(onResult).toHaveBeenCalledWith(result.data, expect.any(Function));
  });

  // Older WebViews do not report cancellation; touching the scanner again must release the picker guard.
  it('resumes camera scanning on interaction after a picker dismisses without a cancel event', async () => {
    renderScanner();
    fireEvent.click(screen.getByRole('button', { name: 'send.scanQRChooseFromGallery' }));
    fireEvent.pointerDown(screen.getByText('Scan a QR code'));
    await act(async () => {
      vi.mocked(useQRScanner).mock.lastCall?.[1].onResult(result);
    });
    expect(onResult).toHaveBeenCalledExactlyOnceWith(result.data, expect.any(Function));
  });
});
