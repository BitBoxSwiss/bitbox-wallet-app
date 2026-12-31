// SPDX-License-Identifier: Apache-2.0

import { ChangeEvent, MouseEvent, ReactNode, useCallback, useEffect, useRef, useState } from 'react';
import { useTranslation } from 'react-i18next';
import { useBackButton } from '@/hooks/backbutton';
import { useMountedRef } from '@/hooks/mount';
import { useQRScanner } from '@/hooks/qrcodescanner';
import { CloseXWhite, FlashWhite, FlashYellow, GalleryWhite } from '@/components/icon';
import { Message } from '@/components/message/message';
import { SpinnerRingAnimated } from '@/components/spinner/SpinnerAnimation';
import { triggerHapticFeedback, triggerLongHapticFeedback } from '@/api/mobile';
import { runningInAndroid } from '@/utils/env';
import { scanQRImage } from '@/utils/scan-qr-image';
import style from './scan-qr.module.css';

const ANIMATION_MS = 300;
const DEFAULT_SCAN_REGION_CENTER_Y = 0.5;

type TRequestClose = (onClosed?: () => void) => void;
type TResetLastResult = () => void;

type TProps = {
  onResult: (result: string, isActive: () => boolean) => void | boolean | Promise<void | boolean>;
  onClose: () => void;
  instruction: string;
  fullscreen?: boolean;
  guideHidden?: boolean;
  children?: ReactNode | ((requestClose: TRequestClose, resetLastResult: TResetLastResult) => ReactNode);
};

export const ScanQR = ({
  onResult,
  onClose,
  instruction,
  fullscreen,
  guideHidden = false,
  children,
}: TProps) => {
  const { t } = useTranslation();
  const mounted = useMountedRef();
  const isAndroid = runningInAndroid();

  const FULLSCREEN_SCAN_REGION_CENTER_Y = isAndroid ? 0.5 : 0.35;

  const videoRef = useRef<HTMLVideoElement>(null);
  const galleryInputRef = useRef<HTMLInputElement>(null);
  const scanRegionCenterY = (
    fullscreen
      ? FULLSCREEN_SCAN_REGION_CENTER_Y
      : DEFAULT_SCAN_REGION_CENTER_Y
  );
  const [open, setOpen] = useState(false);
  const [cameraReady, setCameraReady] = useState(false);
  const [processing, setProcessing] = useState(false);
  const [galleryError, setGalleryError] = useState(false);
  const closingRef = useRef(false);
  const galleryOpenRef = useRef(false);
  const busyRef = useRef(false);
  const processedRef = useRef<string | null>(null);
  const closeTimer = useRef<ReturnType<typeof setTimeout> | null>(null);

  useEffect(() => {
    const raf = requestAnimationFrame(() => setOpen(true));
    return () => {
      cancelAnimationFrame(raf);
      if (closeTimer.current) {
        clearTimeout(closeTimer.current);
      }
    };
  }, []);

  useEffect(() => {
    const input = galleryInputRef.current;
    const handleCancel = () => {
      galleryOpenRef.current = false;
    };
    input?.addEventListener('cancel', handleCancel);
    return () => input?.removeEventListener('cancel', handleCancel);
  }, []);

  const requestClose = useCallback<TRequestClose>((onClosed = onClose) => {
    if (closingRef.current) {
      return;
    }
    closingRef.current = true;
    setOpen(false);
    closeTimer.current = setTimeout(onClosed, ANIMATION_MS);
  }, [onClose]);

  useBackButton(() => {
    requestClose();
    return false;
  });

  const handleValue = useCallback(async (value: string) => {
    const text = value.trim();
    if (!text || galleryOpenRef.current || busyRef.current || closingRef.current) {
      return;
    }
    if (text === processedRef.current) {
      return;
    }
    processedRef.current = text;
    busyRef.current = true;
    setGalleryError(false);
    setProcessing(true);
    // Async consumers must ignore results once this scanner closes or unmounts.
    const isActive = () => mounted.current && !closingRef.current;
    try {
      const accepted = await onResult(text, isActive);
      if (!isActive()) {
        return;
      }
      if (accepted === false) {
        busyRef.current = false;
        setProcessing(false);
        return;
      }
      triggerLongHapticFeedback();
      requestClose();
    } catch (error) {
      if (!isActive()) {
        return;
      }
      console.error(error);
      busyRef.current = false;
      setProcessing(false);
    }
  }, [mounted, onResult, requestClose]);

  const { initErrorMessage, hasFlash, isFlashOn, toggleFlash } = useQRScanner(videoRef, {
    onStart: () => setCameraReady(true),
    onResult: result => handleValue(result.data),
    onError: err => console.error(err),
    scanRegionCenterY,
    stopOnResult: false,
  });

  const handleToggleFlash = () => {
    triggerHapticFeedback();
    toggleFlash();
  };

  const handleGallerySelection = async (event: ChangeEvent<HTMLInputElement>) => {
    galleryOpenRef.current = false;
    const file = event.currentTarget.files?.[0];
    // Allow selecting the same image again after a failed or rejected scan.
    event.currentTarget.value = '';
    if (!file || busyRef.current || closingRef.current) {
      return;
    }
    busyRef.current = true;
    setProcessing(true);
    setGalleryError(false);
    try {
      const result = await scanQRImage(file);
      if (!mounted.current || closingRef.current) {
        return;
      }
      busyRef.current = false;
      setProcessing(false);
      processedRef.current = null;
      await handleValue(result.data);
    } catch {
      if (mounted.current && !closingRef.current) {
        busyRef.current = false;
        setProcessing(false);
        setGalleryError(true);
      }
    }
  };

  const handleBackdropClick = (e: MouseEvent<HTMLDivElement>) => {
    if (e.target === e.currentTarget) {
      requestClose();
    }
  };

  const resetLastResult = useCallback(() => {
    processedRef.current = null;
  }, []);

  const fullscreenClass = fullscreen ? style.fullscreen || '' : '';
  const content = typeof children === 'function' ? children(requestClose, resetLastResult) : children;

  return (
    <div
      className={`${style.backdrop || ''} ${open ? style.backdropOpen || '' : ''} ${fullscreenClass}`}
      onPointerDown={() => {
        // Older WebViews may not emit cancel when the picker is dismissed.
        galleryOpenRef.current = false;
      }}
      onClick={handleBackdropClick}>
      <div
        className={`${style.container || ''} ${open ? style.containerOpen || '' : ''} ${fullscreenClass}`}
        style={{ '--scan-qr-focus-top': `${scanRegionCenterY * 100}%` }}>
        {!cameraReady && !initErrorMessage && (
          <div className={style.spinnerContainer}>
            <SpinnerRingAnimated />
          </div>
        )}

        <video
          className={isAndroid ? style.videoOnAndroid : style.video}
          ref={videoRef}
          poster={`data:image/svg+xml,${encodeURIComponent(
            '<svg xmlns="http://www.w3.org/2000/svg" width="64" height="48"/>'
          )}`}
        />

        <div className={style.overlay}>
          {!isAndroid && (
            <div className={`${style.focus || ''} ${guideHidden ? style.focusHidden || '' : ''}`}>
              <span className={`${style.corner || ''} ${style.topLeft || ''}`} />
              <span className={`${style.corner || ''} ${style.topRight || ''}`} />
              <span className={`${style.corner || ''} ${style.bottomLeft || ''}`} />
              <span className={`${style.corner || ''} ${style.bottomRight || ''}`} />
              <p className={style.instruction}>{instruction}</p>
            </div>
          )}
          {content && (
            <div className={style.contentSlot}>
              {content}
            </div>
          )}
        </div>

        <button
          type="button"
          className={style.closeButton}
          aria-label={t('generic.close')}
          onClick={() => requestClose()}
        >
          <CloseXWhite alt="" />
        </button>

        <input
          ref={galleryInputRef}
          type="file"
          accept="image/*"
          hidden
          aria-label={t('send.scanQRChooseFromGallery')}
          onChange={handleGallerySelection}
        />
        <div className={style.controls}>
          <button
            type="button"
            aria-label={t('send.scanQRChooseFromGallery')}
            disabled={processing}
            onClick={() => {
              if (busyRef.current || closingRef.current) {
                return;
              }
              galleryOpenRef.current = true;
              triggerHapticFeedback();
              galleryInputRef.current?.click();
            }}>
            <GalleryWhite alt="" />
          </button>
          {hasFlash && (
            <button
              type="button"
              onClick={handleToggleFlash}
              aria-label={t('send.scanQRToggleFlash')}
              aria-pressed={isFlashOn}>
              {isFlashOn ? <FlashYellow /> : <FlashWhite />}
            </button>
          )}
        </div>

        {galleryError && (
          <div className={style.galleryError} role="alert">
            <Message type="warning">{t('send.scanQRImageError')}</Message>
          </div>
        )}

        {processing && (
          <div className={style.processingOverlay}>
            <SpinnerRingAnimated />
          </div>
        )}

        {initErrorMessage && (
          <div className={style.error}>
            <p>{initErrorMessage}</p>
          </div>
        )}
      </div>
    </div>
  );
};
