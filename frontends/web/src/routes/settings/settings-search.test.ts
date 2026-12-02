// SPDX-License-Identifier: Apache-2.0

import type { TFunction } from 'i18next';
import { beforeEach, describe, expect, it, vi } from 'vitest';
import {
  filterSettingsSearchItems,
  getSettingsSearchItems,
  groupSearchResultsByPage,
} from './settings-search';

const isLightningFeatureAvailableMock = vi.hoisted(() => vi.fn(() => true));

vi.mock('@/utils/env', () => ({
  debug: false,
  isLightningFeatureAvailable: isLightningFeatureAvailableMock,
  runningInAndroid: () => false,
  runningInIOS: () => false,
}));

const translations: Record<string, string> = {
  'lightning.settings.enableDebugLogs': 'Enable Lightning debug logs',
  'lightning.settings.enableWallet': 'Enable lightning wallet',
  'lightning.settings.title': 'Lightning settings',
  'testnet.activate.title': 'Activate testnet',
  'testnet.deactivate.title': 'Deactivate testnet',
  'testWallet.connect.title': 'Test wallet',
  'testWallet.disconnect.title': 'Disconnect test wallet',

  'lightning.settings.enableWalletDescription': 'Enable lightning wallet description',
  'lightning.settings.description': 'Lightning settings description',
  'testnet.activate.description': 'Explore and test features by using testnet.',
  'testnet.deactivate.description': 'Restart app to exit testnet mode.',
  'testWallet.connect.description': 'Test wallet description',
  'testWallet.disconnect.description': 'Removes the software test wallet.',
};

const t = ((key: string) => translations[key] || key) as TFunction;

const getItems = (
  hasSoftwareKeystore: boolean,
  isLightningEnabled: boolean | undefined,
) => getSettingsSearchItems({
  devices: {},
  hasAccounts: true,
  hasSoftwareKeystore,
  isLightningEnabled,
  isTesting: true,
  t,
});

describe('settings search', () => {
  beforeEach(() => {
    isLightningFeatureAvailableMock.mockReturnValue(true);
  });

  // Notes and the existing PDF action must search into their own Manage destinations.
  it('groups moved actions separately from app preferences', () => {
    const groups = groupSearchResultsByPage(getItems(false, true));
    expect(groups.notes.map(item => item.id)).toEqual(['export-notes', 'import-notes']);
    expect(groups['balance-statement'].map(item => item.id)).toEqual(['export-balance-statement']);
    expect(groups.general.map(item => item.id)).not.toContain('export-notes');
    expect(groups.general.map(item => item.id)).not.toContain('export-balance-statement');
  });

  // Search targets the first device and includes its language setting before device info is loaded.
  it.each([
    { platforms: [], visible: false },
    { platforms: ['bitbox'], visible: false },
    { platforms: ['bitbox02-bootloader'], visible: false },
    { platforms: ['bitbox02'], visible: true },
    { platforms: ['bitbox', 'bitbox02'], visible: false },
  ] as const)('shows device language for platforms $platforms: $visible', ({ platforms, visible }) => {
    const items = getSettingsSearchItems({
      devices: Object.fromEntries(platforms.map((platform, index) => [`device-${index}`, platform])),
      hasAccounts: true,
      hasSoftwareKeystore: false,
      isLightningEnabled: false,
      isTesting: true,
      t,
    });

    expect(items.some(item => item.id === 'device-language')).toBe(visible);
  });

  it.each([
    { isTesting: undefined, title: undefined },
    { isTesting: false, title: 'Activate testnet', description: 'Explore and test features by using testnet.' },
    { isTesting: true, title: 'Deactivate testnet', description: 'Restart app to exit testnet mode.' },
  ])('shows the correct testnet setting for isTesting=$isTesting', ({ isTesting, title, description }) => {
    const items = getSettingsSearchItems({
      devices: {},
      hasAccounts: true,
      hasSoftwareKeystore: false,
      isLightningEnabled: true,
      isTesting,
      t,
    });

    expect(items.find(item => item.id === 'testnet-mode')).toEqual(title === undefined ? undefined : {
      id: 'testnet-mode',
      page: 'advanced',
      title,
      description,
    });
  });

  it('uses the connect title for the test wallet setting when no software wallet exists', () => {
    const results = filterSettingsSearchItems(getItems(false, true), 'test wallet');

    expect(results).toContainEqual({
      id: 'test-wallet',
      page: 'advanced',
      title: 'Test wallet',
      description: 'Test wallet description',
    });
    expect(filterSettingsSearchItems(getItems(false, true), 'disconnect')).toEqual([]);
  });

  it('uses the disconnect title for the test wallet setting when a software wallet exists', () => {
    const results = filterSettingsSearchItems(getItems(true, true), 'disconnect');

    expect(results).toEqual([{
      id: 'test-wallet',
      page: 'advanced',
      title: 'Disconnect test wallet',
      description: 'Removes the software test wallet.',
    }]);
  });

  it('uses the lightning settings title when lightning is enabled', () => {
    const results = filterSettingsSearchItems(getItems(false, true), 'lightning settings');

    expect(results).toContainEqual({
      id: 'lightning-settings',
      page: 'advanced',
      title: 'Lightning settings',
      description: '' // no description for when isLightningEnabled
    });
  });

  it('uses the enable lightning wallet title when lightning is disabled', () => {
    const results = filterSettingsSearchItems(getItems(false, false), 'enable lightning wallet');

    expect(results).toContainEqual({
      id: 'lightning-settings',
      page: 'advanced',
      title: 'Enable lightning wallet',
      description: 'Enable lightning wallet description',
    });
    expect(filterSettingsSearchItems(getItems(false, false), 'debug')).toEqual([]);
  });

  it.each(['debug', 'Enable Lightning debug logs'])('finds the debug logging toggle with "%s"', query => {
    expect(filterSettingsSearchItems(getItems(false, true), query)).toEqual([{
      id: 'lightning-debug-logs',
      page: 'lightning',
      title: 'Enable Lightning debug logs',
      description: '',
    }]);
  });

  it('hides the lightning setting while its state is loading', () => {
    const results = filterSettingsSearchItems(getItems(false, undefined), 'lightning');

    expect(results).toEqual([]);
  });

  it('hides the lightning setting when the lightning feature is unavailable', () => {
    isLightningFeatureAvailableMock.mockReturnValue(false);

    const results = filterSettingsSearchItems(getItems(false, true), 'lightning');

    expect(results).toEqual([]);
  });
});
