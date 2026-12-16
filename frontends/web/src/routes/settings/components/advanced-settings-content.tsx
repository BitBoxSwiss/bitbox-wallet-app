// SPDX-License-Identifier: Apache-2.0

import { useContext } from 'react';
import { useTranslation } from 'react-i18next';
import { EnableCustomFeesToggleSetting } from './advanced-settings/enable-custom-fees-toggle-setting';
import { EnableCoinControlSetting } from './advanced-settings/enable-coin-control-setting';
import { ConnectFullNodeSetting } from './advanced-settings/connect-full-node-setting';
import { EnableTorProxySetting } from './advanced-settings/enable-tor-proxy-setting';
import { LightningSettingsSetting } from './advanced-settings/lightning-settings-setting';
import { UnlockSoftwareKeystore } from './advanced-settings/unlock-software-keystore';
import { RestartInTestnetSetting } from './advanced-settings/restart-in-testnet-setting';
import { ExportLogSetting } from './advanced-settings/export-log-setting';
import { ClearCacheSetting } from './advanced-settings/clear-cache-setting';
import { CustomGapLimitSettings } from './advanced-settings/custom-gap-limit-setting';
import { Entry } from '@/components/guide/entry';
import { EnableAuthSetting } from './advanced-settings/enable-auth-setting';
import { SettingsContent, type TSettingsContentSection } from './settings-content';
import { AppContext } from '@/contexts/AppContext';
import { useAppState } from '@/contexts/app-state-context';
import { isLightningFeatureAvailable } from '@/utils/env';
import {
  isExportLogsSettingVisible,
  isScreenLockSettingVisible,
  isTestWalletSettingVisible,
} from '../settings-availability';

export const AdvancedSettingsContent = () => {
  const { isTesting } = useContext(AppContext);
  const { deviceIDs } = useAppState();

  const sections: TSettingsContentSection[] = [
    {
      id: 'advanced-settings',
      items: [
        ...(isLightningFeatureAvailable() ? [{
          id: 'lightning-settings',
          content: <LightningSettingsSetting />,
        }] : []),
        { id: 'custom-fees', content: <EnableCustomFeesToggleSetting /> },
        { id: 'coin-control', content: <EnableCoinControlSetting /> },
        ...(isScreenLockSettingVisible() ? [{
          id: 'screen-lock',
          content: <EnableAuthSetting />,
        }] : []),
        { id: 'tor-proxy', content: <EnableTorProxySetting /> },
        { id: 'testnet-mode', content: <RestartInTestnetSetting /> },
        { id: 'gap-limit', content: <CustomGapLimitSettings /> },
        ...(isTestWalletSettingVisible({ deviceIDs, isTesting }) ? [{
          id: 'test-wallet',
          content: <UnlockSoftwareKeystore />,
        }] : []),
        { id: 'full-node', content: <ConnectFullNodeSetting /> },
        { id: 'clear-cache', content: <ClearCacheSetting /> },
        ...(isExportLogsSettingVisible() ? [{
          id: 'export-logs',
          content: <ExportLogSetting />,
        }] : []),
      ],
    },
  ];

  return <SettingsContent sections={sections} />;
};

export const AdvancedSettingsGuideEntries = () => {
  const { t } = useTranslation();

  return (
    <>
      <Entry key="guide.settings-electrum.why" entry={{
        text: t('guide.settings-electrum.why.text'),
        title: t('guide.settings-electrum.why.title'),
      }} />
      <Entry key="guide.settings-electrum.tor" entry={{
        text: t('guide.settings-electrum.tor.text'),
        title: t('guide.settings-electrum.tor.title'),
      }} />
    </>
  );
};
