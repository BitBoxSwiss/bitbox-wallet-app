// SPDX-License-Identifier: Apache-2.0

import { useTranslation } from 'react-i18next';
import { Main } from '@/components/layout';
import { View, ViewContent } from '@/components/view/view';
import { useAppState } from '@/contexts/app-state-context';
import { NotesImport } from './components/appearance/notesImport';
import { NotesExport } from './components/appearance/notesExport';
import { ManageHeader } from './components/manage-header';
import { SettingsContent } from './components/settings-content';
import { WithSettingsTabs } from './components/tabs';
import { isNotesSettingsVisible } from './settings-availability';

export const ManageNotes = () => {
  const { t } = useTranslation();
  const { hasAccounts, hasLightningAccount } = useAppState();

  return (
    <Main>
      <ManageHeader title={t('settings.notes.title')} />
      <View fullscreen={false}>
        <ViewContent>
          <WithSettingsTabs hideMobileMenu>
            {isNotesSettingsVisible(hasAccounts, hasLightningAccount) ? (
              <SettingsContent sections={[{
                id: 'notes',
                items: [
                  { id: 'export-notes', content: <NotesExport /> },
                  { id: 'import-notes', content: <NotesImport /> },
                ],
              }]} />
            ) : <p>{t('settings.notes.unavailable')}</p>}
          </WithSettingsTabs>
        </ViewContent>
      </View>
    </Main>
  );
};
