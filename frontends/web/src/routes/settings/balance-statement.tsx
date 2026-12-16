// SPDX-License-Identifier: Apache-2.0

import { useTranslation } from 'react-i18next';
import { Main } from '@/components/layout';
import { View, ViewContent } from '@/components/view/view';
import { useAppState } from '@/contexts/app-state-context';
import { ExportBalanceStatementSetting } from './components/appearance/export-balance-statement-setting';
import { ManageHeader } from './components/manage-header';
import { SettingsContent } from './components/settings-content';
import { WithSettingsTabs } from './components/tabs';
import { isBalanceStatementSettingVisible } from './settings-availability';

export const BalanceStatement = () => {
  const { t } = useTranslation();
  const { activeAccounts, hasAccounts } = useAppState();

  return (
    <Main>
      <ManageHeader title={t('settings.balanceStatement.export.title')} />
      <View fullscreen={false}>
        <ViewContent>
          <WithSettingsTabs hideMobileMenu>
            {isBalanceStatementSettingVisible(hasAccounts) ? (
              <SettingsContent sections={[{
                id: 'balance-statement',
                items: [{
                  id: 'export-balance-statement',
                  content: <ExportBalanceStatementSetting accounts={activeAccounts} />,
                }],
              }]} />
            ) : <p>{t('settings.balanceStatement.export.dialog.noAccounts')}</p>}
          </WithSettingsTabs>
        </ViewContent>
      </View>
    </Main>
  );
};
