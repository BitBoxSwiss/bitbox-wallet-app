// SPDX-License-Identifier: Apache-2.0

import { useTranslation } from 'react-i18next';
import { useLocation } from 'wouter';
import { useAppState } from '@/contexts/app-state-context';
import { View, ViewContent } from '@/components/view/view';
import { Header, Main } from '@/components/layout';
import { useOnlyVisitableOnMobile } from '@/hooks/onlyvisitableonmobile';
import { Tabs, WithSettingsTabs } from './components/tabs';

/** Mobile list of Manage destinations, also rendered as tabs on desktop. */
export const MobileSettings = () => {
  const { t } = useTranslation();
  const [, navigate] = useLocation();
  const { hasBottomNavigation, hasAccounts } = useAppState();
  useOnlyVisitableOnMobile(hasAccounts ? '/settings/manage-accounts' : '/settings/no-accounts');

  return (
    <Main>
      <Header
        variant="navigation"
        desktopTitle={null}
        mobileBackButton={!hasBottomNavigation}
        onBack={hasBottomNavigation ? undefined : () => navigate('/')}
        title={t('settings.manage')}
      />
      <View fullscreen={false}>
        <ViewContent>
          <WithSettingsTabs renderDefaultTabs={false}>
            <Tabs />
          </WithSettingsTabs>
        </ViewContent>
      </View>
    </Main>
  );
};
