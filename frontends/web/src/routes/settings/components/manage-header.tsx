// SPDX-License-Identifier: Apache-2.0

import { useTranslation } from 'react-i18next';
import { useLocation } from 'wouter';
import { Header } from '@/components/layout';
import { useBackNavigation } from '@/contexts/BackNavigationContext';

type TProps = {
  title: string;
  parent?: string;
};

export const ManageHeader = ({ title, parent = '/settings' }: TProps) => {
  const { t } = useTranslation();
  const [, navigate] = useLocation();
  const { goBack } = useBackNavigation();

  return (
    <Header
      variant="navigation"
      desktopTitle={t('settings.manage')}
      hideSidebarToggler
      mobileBackButton
      onBack={() => {
        if (!goBack()) {
          navigate(parent, { replace: true });
        }
      }}
      title={title}
    />
  );
};
