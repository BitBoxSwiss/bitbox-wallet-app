// SPDX-License-Identifier: Apache-2.0

import { useEffect, useRef } from 'react';
import { useTranslation } from 'react-i18next';
import { Main, GuideWrapper, GuidedContent } from '@/components/layout';
import { View, ViewContent } from '@/components/view/view';
import { AdvancedSettingsIcon, AdvancedSettingsIconDark } from '@/components/icon';
import { Guide } from '@/components/guide/guide';
import { Entry } from '@/components/guide/entry';
import { SubTitle } from '@/components/title';
import { useDarkmode } from '@/hooks/darkmode';
import { useMediaQuery } from '@/hooks/mediaquery';
import { Navigate, useSearch } from '@/utils/router-compatability';
import { SimpleMarkup } from '@/utils/markup';
import { DarkmodeToggleSetting } from './components/appearance/darkmodeToggleSetting';
import { DefaultCurrencyDropdownSetting } from './components/appearance/defaultCurrencyDropdownSetting';
import { LanguageDropdownSetting } from './components/appearance/languageDropdownSetting';
import { ActiveCurrenciesDropdownSetting } from './components/appearance/activeCurrenciesDropdownSetting';
import { PortfolioPercentageDropdownSetting } from './components/appearance/portfolioPercentageDropdownSetting';
import { AdvancedSettingsContent, AdvancedSettingsGuideEntries } from './components/advanced-settings-content';
import { ManageHeader } from './components/manage-header';
import { Tab, WithSettingsTabs } from './components/tabs';
import { SettingsContent, type TSettingsContentSection } from './components/settings-content';
import { SETTINGS_HIGHLIGHT_QUERY_PARAM } from './settings-search';

type TProps = {
  showAdvanced?: boolean;
};

export const General = ({ showAdvanced = false }: TProps) => {
  const { t } = useTranslation();
  const isMobile = useMediaQuery('(max-width: 768px)');
  const search = useSearch();
  const highlightedItem = new URLSearchParams(search).get(SETTINGS_HIGHLIGHT_QUERY_PARAM);
  // Preserve links to actions that now have their own Manage destination.
  const movedDestination = (
    highlightedItem === 'export-notes' || highlightedItem === 'import-notes'
      ? '/settings/manage-notes'
      : highlightedItem === 'export-balance-statement' ? '/settings/balance-statement' : undefined
  );

  if (movedDestination) {
    return <Navigate replace to={`${movedDestination}?${search}`} />;
  }

  return (
    <GuideWrapper>
      <GuidedContent>
        <Main>
          <ManageHeader title={t('sidebar.settings')} />
          <View fullscreen={false}>
            <ViewContent>
              <WithSettingsTabs hideMobileMenu>
                <GeneralSettingsContent showAdvanced={showAdvanced} />
              </WithSettingsTabs>
            </ViewContent>
          </View>
        </Main>
      </GuidedContent>
      <GeneralGuide includeAdvanced={!isMobile} />
    </GuideWrapper>
  );
};

export const GeneralSettingsContent = ({ showAdvanced = false }: TProps) => {
  const { t } = useTranslation();
  const isMobile = useMediaQuery('(max-width: 768px)');
  const { isDarkMode } = useDarkmode();
  const advancedRef = useRef<HTMLDivElement>(null);

  useEffect(() => {
    if (showAdvanced && !isMobile) {
      advancedRef.current?.scrollIntoView({ block: 'start' });
    }
  }, [isMobile, showAdvanced]);

  const sections: TSettingsContentSection[] = [{
    id: 'appearance',
    items: [
      { id: 'language', content: <LanguageDropdownSetting /> },
      { id: 'default-currency', content: <DefaultCurrencyDropdownSetting /> },
      { id: 'active-currencies', content: <ActiveCurrenciesDropdownSetting /> },
      { id: 'portfolio-percentage', content: <PortfolioPercentageDropdownSetting /> },
      { id: 'dark-mode', content: <DarkmodeToggleSetting /> },
    ],
    title: <SubTitle>{t('settings.appearance')}</SubTitle>,
  }];

  return (
    <>
      <SettingsContent sections={sections} />
      {isMobile ? (
        <Tab
          icon={isDarkMode ? <AdvancedSettingsIcon width={18} height={18} /> : <AdvancedSettingsIconDark width={18} height={18} />}
          name={t('settings.advancedSettings')}
          url="/settings/advanced-settings"
        />
      ) : (
        <div ref={advancedRef}>
          <SubTitle className="m-top-default">{t('settings.advancedSettings')}</SubTitle>
          <AdvancedSettingsContent />
        </div>
      )}
    </>
  );
};

const GeneralGuide = ({ includeAdvanced }: { includeAdvanced: boolean }) => {
  const { t } = useTranslation();

  return (
    <Guide title={t('guide.guideTitle.appearance')}>
      <Entry key="guide.settings.sats" entry={{
        text: t('guide.settings.sats.text'),
        title: t('guide.settings.sats.title'),
      }} />
      <Entry key="guide.accountRates" entry={{
        link: {
          text: 'www.coingecko.com',
          url: 'https://www.coingecko.com/'
        },
        text: t('guide.accountRates.text'),
        title: t('guide.accountRates.title')
      }} />
      <Entry key="guide.appearancePortfolioPercentageOptions" entry={{
        text: t('guide.appearancePortfolioPercentageOptions.text'),
        title: t('guide.appearancePortfolioPercentageOptions.title'),
      }}>
        <ul>
          <SimpleMarkup
            tagName="li"
            markup={t('guide.appearancePortfolioPercentageOptions.listOptions.0')}
          />
          <SimpleMarkup
            tagName="li"
            markup={t('guide.appearancePortfolioPercentageOptions.listOptions.1')}
          />
        </ul>
      </Entry>
      {includeAdvanced && <AdvancedSettingsGuideEntries />}
    </Guide>
  );
};
