// SPDX-License-Identifier: Apache-2.0

import { useCallback, useEffect } from 'react';
import { useLocation, useRoute } from 'wouter';
import { useAppState } from '@/contexts/app-state-context';
import { usePrevious } from '@/hooks/previous';
import { isLightningFeatureAvailable } from '@/utils/env';

export const AppNavigation = () => {
  const [, navigate] = useLocation();
  const [isMarketSelect] = useRoute('/market/select/:account?');
  const [, bitrefillParams] = useRoute('/market/bitrefill/spend/:account/:region?');
  const bitrefillAccount = bitrefillParams?.account;
  const [, marketParams] = useRoute('/market/:vendor/:action/:account/:region?');
  const { vendor, action, account: marketAccount } = marketParams ?? {};

  const {
    accounts,
    deviceIDs,
    devices,
    hasDevices,
    hasLightningAccount,
    lightningAccount,
  } = useAppState();

  const prevDevices = usePrevious(devices);
  const marketAccountConnected = (
    marketAccount && accounts.some(account => account.code === marketAccount && account.keystore.connected)
  );
  const prevConnectedMarketAccount = usePrevious(marketAccountConnected ? marketAccount : undefined);
  const firstDevice = deviceIDs[0];
  const productName = firstDevice !== undefined && devices[firstDevice];

  const maybeRoute = useCallback(() => {
    const currentURL = window.location.hash.replace(/^#/, '');
    const isIndex = currentURL === '' || currentURL === '/';
    const inAccounts = currentURL.startsWith('/account/');

    // QT and Android start their apps in '/index.html' and '/android_asset/web/index.html' respectively
    // This re-routes them to '/' so we have a simpler uri structure
    if (isIndex && currentURL !== '/' && (!accounts || accounts.length === 0)) {
      navigate('/');
      return;
    }
    // Leave views that require regular accounts when none remain.
    const canNavigateWithLightningAccount = (
      currentURL.startsWith('/account-summary')
      || currentURL === '/accounts/all'
    );
    const requiresRegularAccount = (
      currentURL.startsWith('/account-summary')
      || currentURL.startsWith('/add-account')
      || currentURL.startsWith('/settings/manage-accounts')
      || currentURL.startsWith('/accounts/')
    );
    const shouldRedirectNoRegularAccount = (
      !canNavigateWithLightningAccount
      || !hasLightningAccount
    );
    if (accounts.length === 0 && requiresRegularAccount && shouldRedirectNoRegularAccount) {
      navigate(hasLightningAccount ? '/account-summary' : '/');
      return;
    }
    // if no devices are registered on specified views route to /
    if (
      !hasDevices
      && (
        currentURL.startsWith('/settings/device-settings/')
        || currentURL.startsWith('/manage-backups/')
      )
    ) {
      navigate('/');
      return;
    }
    // if device is connected or in boothloader mode route to device settings
    if (
      hasDevices
      && firstDevice
      && (
        currentURL === '/settings/no-device-connected'
        || (isIndex && productName === 'bitbox02-bootloader')
      )
    ) {
      navigate(`/settings/device-settings/${firstDevice}`);
      return;
    }
    // if on an account that isn't registered route to /
    if (inAccounts && !accounts.some(account => currentURL.startsWith('/account/' + account.code))) {
      navigate('/');
      return;
    }
    // if on index page and have an account or Lightning, route to /account-summary
    if (isIndex && (accounts.length || hasLightningAccount)) {
      // replace current history entry so that the user cannot go back to "index"
      navigate('/account-summary?with-chart-animation=true', { replace: true });
      return;
    }
    // Remembered accounts stay visible after unplugging, but their widgets require a connected device.
    const isBitsuranceWidget = vendor === 'bitsurance' && action === 'widget';
    if (
      accounts.length && action && (isBitsuranceWidget || ['buy', 'sell', 'spend'].includes(action))
      && marketAccount && prevConnectedMarketAccount === marketAccount && !marketAccountConnected
    ) {
      navigate(isBitsuranceWidget
        ? `/market/bitsurance/${marketAccount}`
        : `/market/select/${marketAccount}?tab=${action}`, { replace: true });
      return;
    }
    // Wait for the Lightning account before allowing marketplace routes without regular accounts.
    if (
      accounts.length === 0
      && currentURL.startsWith('/market/')
      && (lightningAccount !== undefined || !isLightningFeatureAvailable())
    ) {
      const canUseLightning = (
        hasLightningAccount && (
          isMarketSelect
          || bitrefillAccount === lightningAccount?.code
        )
      );
      if (!canUseLightning) {
        navigate('/');
        return;
      }
    }
    // if in no-accounts settings and has account go to manage-accounts
    if (accounts.length && currentURL === '/settings/no-accounts') {
      navigate('/settings/manage-accounts');
      return;
    }

  }, [accounts, action, bitrefillAccount, firstDevice, hasDevices, hasLightningAccount, isMarketSelect, lightningAccount, marketAccount, marketAccountConnected, navigate, prevConnectedMarketAccount, productName, vendor]);

  useEffect(() => {
    const oldDeviceIDList = Object.keys(prevDevices || {});
    const newDeviceIDList: string[] = Object.keys(devices);

    // If a device is newly connected, we route to the settings.
    if (
      newDeviceIDList.length > 0
      && newDeviceIDList[0] !== oldDeviceIDList[0]
    ) {
      // We only route to settings if it is a bb01 or a bb02 bootloader.
      // The bitbox02 wizard itself is mounted globally (see BitBox02Wizard) so it can be unlocked
      // anywhere at any time.
      // We don't bother implementing the same for the bitbox01.
      // The bb02 bootloader screen is not full screen, so we don't mount it globally and instead
      // route to it.
      const firstNewDevice = newDeviceIDList[0];
      if (firstNewDevice) {
        const productName = devices[firstNewDevice];
        if (productName === 'bitbox' || productName === 'bitbox02-bootloader') {
          navigate(`/settings/device-settings/${firstNewDevice}`);
          return;
        }
      }
    }
    maybeRoute();
  }, [devices, maybeRoute, navigate, prevDevices]);

  return null;
};
