// SPDX-License-Identifier: Apache-2.0

import { useTranslation } from 'react-i18next';
import { useAppState } from '@/contexts/app-state-context';
import { Navigate } from '@/utils/router-compatability';
import { Bluetooth } from '@/components/bluetooth/bluetooth';
import { GuideWrapper, GuidedContent, Main } from '@/components/layout';
import { ViewContent, View } from '@/components/view/view';
import { WithSettingsTabs } from '@/routes/settings/components/tabs';
import { ManageDeviceGuide } from './bitbox02/settings-guide';
import { ManageHeader } from '@/routes/settings/components/manage-header';
import styles from './no-device-connected.module.css';

type TProps = {
  accounts?: boolean;
};

export const NoDeviceConnected = ({ accounts = false }: TProps) => {
  const { t } = useTranslation();
  const { hasAccounts } = useAppState();

  if (accounts && hasAccounts) {
    return <Navigate replace to="/settings/manage-accounts" />;
  }

  return (
    <GuideWrapper>
      <GuidedContent>
        <Main>
          <ManageHeader title={t(accounts ? 'manageAccounts.title' : 'sidebar.device')} />
          <View fullscreen={false}>
            <ViewContent>
              <WithSettingsTabs hideMobileMenu>
                <div className={styles.noDevice}>
                  {t('deviceSettings.noDevice')}
                </div>
                <Bluetooth />
              </WithSettingsTabs>
            </ViewContent>
          </View>
        </Main>
      </GuidedContent>
      <ManageDeviceGuide />
    </GuideWrapper>
  );
};
