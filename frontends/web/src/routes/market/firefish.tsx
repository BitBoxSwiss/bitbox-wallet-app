// SPDX-License-Identifier: Apache-2.0

import { useCallback, useContext, useEffect } from 'react';
import { useTranslation } from 'react-i18next';
import { useParams } from 'wouter';
import { AppContext } from '@/contexts/AppContext';
import { type TAccountCode } from '@/api/account';
import { getFirefishInfo, type TMarketAction } from '@/api/market';
import { useAccountSynced } from '@/hooks/account';
import { UseDisableBackButton } from '@/hooks/backbutton';
import { useVendorIframeResizeHeight } from '@/hooks/vendor-iframe-resize-height';
import { useMarketIframeActive } from '@/hooks/vendor-iframe-active';
import { getVendorIframeMessageTarget, postMessageToVendorIframe, type TVendorIframeMessageTarget } from '@/hooks/vendor-iframe-message';
import { Header } from '@/components/layout';
import { Spinner } from '@/components/spinner/Spinner';
import { Message } from '@/components/message/message';
import { getURLOrigin } from '@/utils/url';
import { MarketGuide } from './guide';
import style from './iframe.module.css';

type TProps = {
  action: TMarketAction;
};

type TRouteParams = {
  code: TAccountCode;
};

// Map languages supported by Firefish
const localeMapping: Readonly<Record<string, string>> = {
  de: 'de-DE',
  en: 'en-US',
  es: 'es-ES', // (in progress)
  pl: 'pl-PL', // (in progress)
};

export const Firefish = ({
  action,
}: TProps) => {
  const { code = '' } = useParams<TRouteParams>();
  const { i18n, t } = useTranslation();
  const { isDevServers } = useContext(AppContext);
  const { containerRef, height, iframeLoaded, iframeRef, onIframeLoad } = useVendorIframeResizeHeight();


  const fetchFirefishInfo = useCallback(() => getFirefishInfo(action, code), [action, code]);

  const firefishInfo = useAccountSynced(code, fetchFirefishInfo);

  const syncInProgress = !firefishInfo?.success && firefishInfo?.errorMessage === 'syncInProgress';

  useMarketIframeActive(firefishInfo?.success === true && !syncInProgress);

  const locale = i18n.resolvedLanguage ? localeMapping[i18n.resolvedLanguage] : 'en-US';

  console.log(locale);

  const handleConfiguration = useCallback(async (target: TVendorIframeMessageTarget) => {
    if (
      !firefishInfo?.success
    ) {
      return;
    }
    postMessageToVendorIframe(target, {
      event: 'configuration',
      widgetUrl: firefishInfo.widgetUrl,
      // ref: firefishInfo.ref,
      // utm: firefishInfo.utm,
      // theme: isDarkMode ? 'dark' : 'light',
      locale: i18n.resolvedLanguage ? localeMapping[i18n.resolvedLanguage] : 'en',
    });
  }, [firefishInfo, i18n.resolvedLanguage]);

  const handleMessage = useCallback(async (event: MessageEvent) => {
    if (!firefishInfo?.success) {
      return;
    }

    const target = getVendorIframeMessageTarget(event, iframeRef.current);
    const fromWrapper = target && (isDevServers || target.origin === getURLOrigin(firefishInfo.url));
    // Bitrefill sends payments to window.top, bypassing the wrapper. Bind those
    // messages to its current inner iframe as well as the Bitrefill origin.
    const wrapper = iframeRef.current?.contentWindow;
    const fromBitrefill = (
      event.origin === getURLOrigin(firefishInfo.widgetUrl)
      && wrapper && wrapper.length > 0 && event.source === wrapper[0]
    );
    if (!fromWrapper && !fromBitrefill) {
      return;
    }

    const data = typeof event.data === 'string' ? JSON.parse(event.data) : event.data;

    switch (data.event) {
    case 'request-configuration': {
      if (fromWrapper) {
        handleConfiguration(target);
      }
      break;
    }
    default: {
      break;
    }
    }
  }, [firefishInfo, handleConfiguration, iframeRef, isDevServers]);

  useEffect(() => {
    window.addEventListener('message', handleMessage);
    return () => {
      window.removeEventListener('message', handleMessage);
    };
  }, [handleMessage]);

  return (
    <div className="contentWithGuide">
      <div className="container">
        <div className="innerContainer">
          <div className={style.header}>
            <Header
              variant="navigation"
              mobileBackButton
              title={t('generic.loan')} />
          </div>
          <div ref={containerRef} className={style.container}>
            <div style={{ height }}>
              <UseDisableBackButton />
              {!iframeLoaded && (
                syncInProgress ? (
                  <Spinner text={t('account.syncing')} />
                ) : (
                  <Spinner text={t('loading')} />
                )
              )}
              { firefishInfo?.success ? (
                <iframe
                  onLoad={() => {
                    onIframeLoad();
                  }}
                  ref={iframeRef}
                  title="Firefish"
                  width="100%"
                  height={height}
                  frameBorder="0"
                  className={`${style.iframe || ''} ${!iframeLoaded && style.hide || ''}`}
                  allow="camera; clipboard-write;"
                  src={firefishInfo.url}>
                </iframe>
              ) : (
                firefishInfo?.success === false && (
                  <Message type="error">
                    {firefishInfo?.errorMessage
                      ? firefishInfo.errorMessage
                      : t('genericError')}
                  </Message>
                )
              )}
            </div>
          </div>
        </div>
      </div>
      <MarketGuide
        vendor="firefish"
        translationContext="crypto"
        // terms={
        //   <FirefishTerms
        //     account={account}
        //     readOnly
        //   />
        // }
      />
    </div>
  );

};
