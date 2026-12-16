// SPDX-License-Identifier: Apache-2.0

import { ReactNode, useEffect, useRef, useState } from 'react';
import { useTranslation } from 'react-i18next';
import { useLocation } from 'wouter';
import { NavLink } from '@/utils/router-compatability';
import type { TPlatformName } from '@/api/devices';
import { useLoad } from '@/hooks/api';
import { useAppState } from '@/contexts/app-state-context';
import { getVersion } from '@/api/bitbox02';
import { useDarkmode } from '@/hooks/darkmode';
import { SettingsItem } from './settingsItem/settingsItem';
import { SettingsSearchContent } from './settings-search-content';
import { Button, SearchInput } from '@/components/forms';
import { useSettingsSearch } from '../use-settings-search';
import {
  RedDot,
  CogLight,
  CogDark,
  AccountsIconLight,
  AccountsIconDark,
  InfoIconLight,
  InfoIconDark,
  USBLight,
  USBDark,
  LoupeBlue,
  PasteDark,
  PasteLight,
  OutlinedUploadDark,
  OutlinedUploadLight,
} from '@/components/icon';
import { useMediaQuery } from '@/hooks/mediaquery';
import { isNotesSettingsVisible, isBalanceStatementSettingVisible } from '../settings-availability';
import styles from './tabs.module.css';

type TWithSettingsTabsProps = {
  children: ReactNode;
  hideMobileMenu?: boolean;
  renderDefaultTabs?: boolean;
};

export const WithSettingsTabs = ({
  children,
  hideMobileMenu,
  renderDefaultTabs = true,
}: TWithSettingsTabsProps) => {
  const { t } = useTranslation();
  const isMobile = useMediaQuery('(max-width: 768px)');
  const { devices, hasAccounts } = useAppState();

  const [showSearchBar, setShowSearchBar] = useState(false);
  const searchInputRef = useRef<HTMLInputElement>(null);
  const {
    searchResults,
    searchTerm,
    showSearchResults,
    updateSearchTerm,
  } = useSettingsSearch({
    devices,
    hasAccounts,
  });
  const showDesktopSearchBar = showSearchBar || searchTerm.trim().length > 0;
  const showSearchBarInput = isMobile || showDesktopSearchBar;

  useEffect(() => {
    if (!isMobile && showSearchBarInput) {
      searchInputRef.current?.focus();
    }
  }, [isMobile, showSearchBarInput]);

  return (
    <>
      {showSearchBarInput ? (
        <div className={styles.searchContainer}>
          <SearchInput
            autoFocus={!isMobile}
            onChange={event => updateSearchTerm(event.currentTarget.value)}
            onClear={() => updateSearchTerm('')}
            placeholder={t('generic.search')}
            ref={searchInputRef}
            value={searchTerm}
            variant="clear"
          />
        </div>
      ) : null}
      {renderDefaultTabs ? (
        <div className="hide-on-small">
          <div className={styles.desktopTabsRow}>
            <Tabs hideMobileMenu={hideMobileMenu} />
            <div className={styles.searchToggleContainer}>
              <Button
                className={styles.searchButton}
                onClick={() => {
                  if (showDesktopSearchBar) {
                    setShowSearchBar(false);
                    updateSearchTerm('');
                  } else {
                    setShowSearchBar(true);
                  }
                }}
                transparent
              >
                {showDesktopSearchBar ? (
                  <>✕ {t('generic.close')}</>
                ) : (
                  <>
                    <LoupeBlue className={styles.loupe} />
                    {t('generic.searchButton')}
                  </>
                )}
              </Button>
            </div>
          </div>
        </div>
      ) : null}
      {showSearchResults ? (
        <SettingsSearchContent
          devices={devices}
          searchResults={searchResults}
        />
      ) : children}
    </>
  );
};

type TTab = {
  name: string;
  url: string;
  hideMobileMenu?: boolean;
  canUpgrade?: boolean;
  icon?: ReactNode;
  activePaths?: string[];
};

export const Tab = ({
  name,
  url,
  hideMobileMenu,
  canUpgrade,
  icon,
  activePaths = [],
}: TTab) => {
  const [pathname, navigate] = useLocation();
  const isMobile = useMediaQuery('(max-width: 768px)');

  const upgradeDot = (
    canUpgrade ? (
      <RedDot className={styles.canUpgradeDot} width={8} height={8} />
    ) : null
  );

  const isManageDeviceItem = url.includes('device-settings');
  const showRedDotOnMobile = isManageDeviceItem && canUpgrade;

  const settingName = (
    icon ? (
      <div className={styles.iconContainer}>
        {icon}
        <span>{name}</span>
      </div>
    ) : (
      <div>{name}</div>
    )
  );

  if (!hideMobileMenu) {
    // Manage destinations are rows on mobile and tabs on desktop.
    return (
      <div key={url} className="show-on-small">
        <SettingsItem
          settingName={settingName}
          onClick={() => navigate(url)}
          canUpgrade={showRedDotOnMobile}
        />
      </div>
    );
  }

  return (
    <NavLink
      key={url}
      className={({ isActive }) => isActive || activePaths.includes(pathname) ? `${styles.active || ''} hide-on-small` : 'hide-on-small'}
      to={url}
      aria-current={pathname === url || activePaths.includes(pathname) ? 'page' : undefined}
    >
      {isMobile ? settingName : name}
      {upgradeDot}
    </NavLink>
  );
};

type TTabWithVersionCheck = TTab & {
  deviceID: string;
  device: TPlatformName;
};

const TabWithVersionCheck = ({ deviceID, device, ...props }: TTabWithVersionCheck) => {
  const isBitBox02 = device === 'bitbox02';
  const versionInfo = useLoad(isBitBox02 ? () => getVersion(deviceID) : null, [deviceID]);
  return (
    <Tab
      canUpgrade={versionInfo ? versionInfo.canUpgrade : false}
      {...props}
    />
  );
};

type TTabs = {
  hideMobileMenu?: boolean;
};

export const Tabs = ({ hideMobileMenu }: TTabs) => {
  const { t } = useTranslation();
  const { isDarkMode } = useDarkmode();
  const { deviceIDs, devices, hasAccounts, hasLightningAccount } = useAppState();

  return (
    <div className={styles.container}>
      {hasAccounts ? (
        <Tab
          icon={isDarkMode ? <AccountsIconLight className={styles.tabIcon} /> : <AccountsIconDark className={styles.tabIcon} />}
          key="manage-accounts"
          hideMobileMenu={hideMobileMenu}
          name={t('manageAccounts.title')}
          url="/settings/manage-accounts"
        />
      ) : (
        <Tab
          icon={isDarkMode ? <AccountsIconLight className={styles.tabIcon} /> : <AccountsIconDark className={styles.tabIcon} />}
          key="no-accounts"
          hideMobileMenu={hideMobileMenu}
          name={t('manageAccounts.title')}
          url="/settings/no-accounts"
        />
      )}
      {isNotesSettingsVisible(hasAccounts, hasLightningAccount) && (
        <Tab
          icon={isDarkMode ? <PasteLight className={styles.tabIcon} /> : <PasteDark className={styles.tabIcon} />}
          hideMobileMenu={hideMobileMenu}
          name={t('settings.notes.title')}
          url="/settings/manage-notes"
        />
      )}
      {deviceIDs.length ? deviceIDs.map(id => (
        <TabWithVersionCheck
          icon={isDarkMode ? <USBLight className={styles.tabIcon} /> : <USBDark className={styles.tabIcon} />}
          key={`device-${id}`}
          deviceID={id}
          device={devices[id] as TPlatformName}
          hideMobileMenu={hideMobileMenu}
          name={t('sidebar.device')}
          url={`/settings/device-settings/${id}`}
        />
      )) : (
        <Tab
          icon={isDarkMode ? <USBLight className={styles.tabIcon} /> : <USBDark className={styles.tabIcon} />}
          key="no-device"
          hideMobileMenu={hideMobileMenu}
          name={t('sidebar.device')}
          url="/settings/no-device-connected"
        />
      )}
      {isBalanceStatementSettingVisible(hasAccounts) && (
        <Tab
          icon={isDarkMode ? <OutlinedUploadLight className={styles.tabIcon} /> : <OutlinedUploadDark className={styles.tabIcon} />}
          hideMobileMenu={hideMobileMenu}
          name={t('settings.balanceStatement.export.title')}
          url="/settings/balance-statement"
        />
      )}
      <Tab
        icon={isDarkMode ? <InfoIconLight className={styles.tabIcon} /> : <InfoIconDark className={styles.tabIcon} />}
        key="about"
        hideMobileMenu={hideMobileMenu}
        name={t('settings.about')}
        url="/settings/about"
      />
      <Tab
        icon={isDarkMode ? <CogLight className={styles.tabIcon} /> : <CogDark className={styles.tabIcon} />}
        hideMobileMenu={hideMobileMenu}
        name={t('sidebar.settings')}
        url="/settings/general"
        activePaths={['/settings/advanced-settings', '/settings/electrum', '/settings/lightning-settings']}
      />
    </div>
  );
};
