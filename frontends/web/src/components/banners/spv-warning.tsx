// SPDX-License-Identifier: Apache-2.0

import { useTranslation } from 'react-i18next';
import { getSPVStatus, subscribeSPVStatus } from '@/api/coins';
import { useSync } from '@/hooks/api';
import { Message } from '@/components/message/message';

export const SPVWarning = () => {
  const { t } = useTranslation();
  const status = useSync(getSPVStatus, cb => {
    // Keep showing updates while requests overlap, but never let a late
    // response overwrite a newer verification result.
    let requested = 0;
    let applied = 0;
    return subscribeSPVStatus(() => {
      const id = ++requested;
      getSPVStatus().then(result => {
        if (id > applied) {
          applied = id;
          cb(result);
        }
      }).catch(console.error);
    });
  });
  if (!status?.success || !status.hasVerificationFailures) {
    return null;
  }
  return <Message type="warning"><span role="alert">{t('warning.spvFailed')}</span></Message>;
};
