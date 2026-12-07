// SPDX-License-Identifier: Apache-2.0

import i18n from '../../../../__mocks__/i18n';
import { render, screen } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { beforeEach, describe, expect, it, vi } from 'vitest';
import { Router } from 'wouter';
import { memoryLocation } from 'wouter/memory-location';
import { useAppState, type TAppState } from '@/contexts/app-state-context';
import { useMediaQuery } from '@/hooks/mediaquery';
import en from '@/locales/en/app.json';
import { Tabs } from './tabs';

vi.mock('@/contexts/app-state-context', () => ({ useAppState: vi.fn() }));
vi.mock('@/hooks/mediaquery', () => ({ useMediaQuery: vi.fn() }));
vi.mock('@/hooks/darkmode', () => ({ useDarkmode: () => ({ isDarkMode: false }) }));
vi.mock('@/hooks/api', () => ({ useLoad: () => ({ canUpgrade: true }) }));

i18n.addResourceBundle('en', 'translation', en);

const emptyState: TAppState = {
  accounts: [],
  activeAccounts: [],
  deviceIDs: [],
  devices: {},
  hasAccounts: false,
  hasBottomNavigation: false,
  hasDevices: false,
  hasLightningAccount: false,
  isBitboxBootloader: false,
  lightningAccount: null,
};

const renderTabs = (state: Partial<TAppState> = {}, path = '/settings', mobile = false) => {
  vi.mocked(useMediaQuery).mockReturnValue(mobile);
  vi.mocked(useAppState).mockReturnValue({ ...emptyState, ...state });
  const location = memoryLocation({ path, record: true });
  render(<Router hook={location.hook}><Tabs hideMobileMenu={!mobile} /></Router>);
  return location;
};

describe('Manage navigation', () => {
  beforeEach(() => {
    vi.mocked(useMediaQuery).mockReturnValue(false);
  });

  // An account makes notes and PDF export available as their own ordered destinations.
  it('shows the desktop destinations with Settings last', () => {
    renderTabs({ hasAccounts: true });
    expect(screen.getAllByRole('link').map(link => link.textContent)).toEqual([
      'Manage accounts', 'Manage notes', 'Manage device', 'Export statement of balance', 'About', 'Settings',
    ]);
    expect(screen.getByRole('link', { name: 'Manage notes' })).toHaveAttribute('href', '/settings/manage-notes');
    expect(screen.getByRole('link', { name: 'Export statement of balance' })).toHaveAttribute('href', '/settings/balance-statement');
  });

  // With no wallet, account/device connection remains available but wallet-only actions are absent.
  it('hides notes and PDF export without accounts', () => {
    renderTabs();
    expect(screen.getByRole('link', { name: 'Manage accounts' })).toHaveAttribute('href', '/settings/no-accounts');
    expect(screen.getByRole('link', { name: 'Manage device' })).toHaveAttribute('href', '/settings/no-device-connected');
    expect(screen.queryByRole('link', { name: 'Manage notes' })).not.toBeInTheDocument();
    expect(screen.queryByRole('link', { name: 'Export statement of balance' })).not.toBeInTheDocument();
  });

  // Lightning notes remain accessible even when there are no on-chain accounts for PDF export.
  it('shows notes for a Lightning-only wallet', () => {
    renderTabs({ hasLightningAccount: true });
    expect(screen.getByRole('link', { name: 'Manage notes' })).toBeInTheDocument();
    expect(screen.queryByRole('link', { name: 'Export statement of balance' })).not.toBeInTheDocument();
  });

  // Existing advanced links belong to Settings after its controls move into the desktop page.
  it('keeps Settings selected on the existing advanced URL', () => {
    renderTabs({}, '/settings/advanced-settings');
    expect(screen.getByRole('link', { name: 'Settings' })).toHaveAttribute('aria-current', 'page');
    expect(screen.queryByRole('link', { name: 'Advanced settings' })).not.toBeInTheDocument();
  });

  // The mobile menu uses actionable rows that navigate to the same destinations as desktop tabs.
  it('opens notes from the mobile Manage menu', async () => {
    const location = renderTabs({ hasAccounts: true }, '/settings', true);
    await userEvent.setup().click(screen.getByRole('button', { name: 'Manage notes' }));
    expect(location.history.at(-1)).toBe('/settings/manage-notes');
    expect(screen.queryByRole('link')).not.toBeInTheDocument();
  });
});
