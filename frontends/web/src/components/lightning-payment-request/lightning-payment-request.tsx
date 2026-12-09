// SPDX-License-Identifier: Apache-2.0

import { useCallback, useEffect, useRef, useState } from 'react';
import { useTranslation } from 'react-i18next';
import { useLocation } from 'wouter';
import { getLightningURI, getParsePaymentInput, postClearLightningURI, subscribeLightningURI, type TLightningURI, type TPaymentInput } from '@/api/lightning';
import { toLightningErrorMessage } from '@/api/lightning-errors';
import { useSync } from '@/hooks/api';
import { UseDisableBackButton } from '@/hooks/backbutton';
import { useLightning } from '@/hooks/lightning';
import { useMediaQuery } from '@/hooks/mediaquery';
import { isLightningFeatureAvailable } from '@/utils/env';
import { ReviewStep } from '@/routes/lightning/send/components/review-step';
import { SuccessStep } from '@/routes/lightning/send/components/success-step';
import { LightningTestnetGuard } from '@/routes/lightning/testnet-warning';
import { Button } from '@/components/forms';
import { Header } from '@/components/layout';
import { Message } from '@/components/message/message';
import { Spinner } from '@/components/spinner/Spinner';
import { View, ViewButtons, ViewContent, ViewHeader } from '@/components/view/view';

type TProps = {
  input: string;
  lookupHost: string | undefined;
  onClose: () => void;
};

const PaymentRequest = ({ input, lookupHost, onClose }: TProps) => {
  const { t } = useTranslation();
  const isMobile = useMediaQuery('(max-width: 768px)');
  const { isLightningReady, lightningAccount, lightningSDKStatus } = useLightning();
  const [paymentInput, setPaymentInput] = useState<TPaymentInput>();
  const [error, setError] = useState<string>();
  const [isSending, setIsSending] = useState(false);
  const [success, setSuccess] = useState(false);
  const [awaitingLookupApproval, setAwaitingLookupApproval] = useState(Boolean(lookupHost));

  useEffect(() => {
    if (!isLightningReady || awaitingLookupApproval || paymentInput || error) {
      return;
    }
    let cancelled = false;
    getParsePaymentInput({ s: input }).then(result => {
      if (!cancelled) {
        setPaymentInput(result);
      }
    }).catch(err => {
      if (!cancelled) {
        setError(toLightningErrorMessage(t, err));
      }
    });
    return () => {
      cancelled = true;
    };
  }, [awaitingLookupApproval, error, input, isLightningReady, paymentInput, t]);

  const backToPaymentInput = useCallback((message?: string) => {
    setIsSending(false);
    if (message) {
      setError(message);
    } else {
      onClose();
    }
  }, [onClose]);

  const onSuccess = useCallback(() => {
    setIsSending(false);
    setSuccess(true);
  }, []);

  const message = (
    error || (lightningAccount === null
      ? t('lightning.send.activationRequired')
      : lightningSDKStatus === 'failed' ? t('lightning.initializationFailed') : undefined)
  );

  return (
    <View fitContent onClose={isSending || isMobile ? undefined : onClose}>
      <Header variant="fullscreen" title={t('lightning.send.title')} mobileBackButton={isMobile && !isSending} onBack={onClose} />
      <ViewHeader className="hide-on-small" title={t('lightning.send.title')} />
      {success ? (
        <>
          <SuccessStep onAddContact={onClose} onDone={onClose} />
          <ViewButtons><Button primary onClick={onClose}>{t('button.done')}</Button></ViewButtons>
        </>
      ) : paymentInput && !error ? (
        <ReviewStep
          paymentInput={paymentInput}
          backToPaymentInput={backToPaymentInput}
          onSendingChange={setIsSending}
          onSuccess={onSuccess}
        />
      ) : message ? (
        <>
          <ViewContent>
            <Message type="warning">{message}</Message>
          </ViewContent>
          <ViewButtons><Button secondary onClick={onClose}>{t('dialog.cancel')}</Button></ViewButtons>
        </>
      ) : isLightningReady && awaitingLookupApproval ? (
        <>
          <ViewContent>
            <Message>{t('lightning.send.lookupPrompt')} <bdi dir="ltr">{lookupHost}</bdi></Message>
          </ViewContent>
          <ViewButtons>
            <Button primary onClick={() => setAwaitingLookupApproval(false)}>{t('button.continue')}</Button>
            <Button secondary onClick={onClose}>{t('dialog.cancel')}</Button>
          </ViewButtons>
        </>
      ) : (
        <Spinner text={isLightningReady ? t('loading') : t('lightning.initializing')} />
      )}
      {isSending && <UseDisableBackButton />}
    </View>
  );
};

export const LightningPaymentRequest = () => {
  const available = isLightningFeatureAvailable();
  const request = useSync(
    available ? getLightningURI : null,
    available ? subscribeLightningURI : null,
    value => value.revision,
  );
  const [activeRequest, setActiveRequest] = useState<TLightningURI | null>(null);
  const handledRevision = useRef(0);
  const [pathname] = useLocation();
  // Keep existing transaction and setup screens usable until the user leaves them.
  const busy = (
    /^\/lightning\/(send|activate|topup|close-withdraw-funds|claim-top-up|deactivate)\/?$/.test(pathname)
    || /^\/account\/[^/]+\/send(?:\/|$)/.test(pathname)
    || pathname === '/market/swap'
  );

  useEffect(() => {
    if (activeRequest !== null || busy || !request || request.input === null || request.revision <= handledRevision.current) {
      return;
    }
    handledRevision.current = request.revision;
    setActiveRequest(request);
    postClearLightningURI(request.revision).catch(console.error);
  }, [activeRequest, busy, request]);

  const dismiss = useCallback(() => setActiveRequest(null), []);

  if (activeRequest === null || activeRequest.input === null) {
    return null;
  }
  return (
    <View fullscreen scrollableContent withMobileSafetyMargin width="720px">
      <LightningTestnetGuard active onCancel={dismiss}>
        <PaymentRequest key={activeRequest.revision} input={activeRequest.input} lookupHost={activeRequest.lookupHost} onClose={dismiss} />
      </LightningTestnetGuard>
    </View>
  );
};
