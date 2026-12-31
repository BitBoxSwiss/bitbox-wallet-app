// SPDX-License-Identifier: Apache-2.0

import { useTranslation } from 'react-i18next';
import { Main, GuideWrapper, GuidedContent } from '@/components/layout';
import { View, ViewContent } from '@/components/view/view';
import { Guide } from '@/components/guide/guide';
import { useMediaQuery } from '@/hooks/mediaquery';
import { WithSettingsTabs } from './components/tabs';
import { ManageHeader } from './components/manage-header';
import { AdvancedSettingsContent, AdvancedSettingsGuideEntries } from './components/advanced-settings-content';
import { General } from './general';

export const AdvancedSettings = () => {
  const { t } = useTranslation();
  const isMobile = useMediaQuery('(max-width: 768px)');

  if (!isMobile) {
    return <General showAdvanced />;
  }

  return (
    <GuideWrapper>
      <GuidedContent>
        <Main>
          <ManageHeader title={t('settings.advancedSettings')} parent="/settings/general" />
          <View fullscreen={false}>
            <ViewContent>
              <WithSettingsTabs hideMobileMenu>
                <AdvancedSettingsContent />
              </WithSettingsTabs>
            </ViewContent>
          </View>
        </Main>
      </GuidedContent>
      <Guide title={t('guide.guideTitle.advancedSettings')}>
        <AdvancedSettingsGuideEntries />
      </Guide>
    </GuideWrapper>
  );
};
