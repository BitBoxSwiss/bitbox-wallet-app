// SPDX-License-Identifier: Apache-2.0

import { useTranslation } from 'react-i18next';
import { getSPVStatus, subscribeSPVStatus } from '@/api/coins';
import { useSync } from '@/hooks/api';
import { Message } from '@/components/message/message';

export const SPVWarning = () => {
  const { t } = useTranslation();
  const status = useSync(getSPVStatus, subscribeSPVStatus);
  if (!status?.success || !status.hasVerificationFailures) {
    return null;
  }
  return <Message type="warning"><span role="alert">{t('warning.spvFailed')}</span></Message>;
};
