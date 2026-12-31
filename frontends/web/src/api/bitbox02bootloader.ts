// SPDX-License-Identifier: Apache-2.0

import { apiGet, apiPost } from '@/utils/request';
import { subscribeEndpoint, TSubscriptionCallback } from './subscribe';
import type { TSuccessResponse } from './response';

type TProduct =
  'bitbox02-multi'
  | 'bitbox02-btconly'
  | 'bitbox02-plus-multi'
  | 'bitbox02-plus-btconly';

export type TStatus = {
  upgrading: boolean;
  errMsg?: string;
  progress: number;
  upgradeSuccessful: boolean;
  erased: boolean;
  product: TProduct;
  // The version being installed, or empty when no version applies.
  targetFirmwareVersion: string;
  development: boolean;
  // This is true if there is more than one upgrade to be performed (intermediate and final).
  additionalUpgradeFollows: boolean;
};

export const getStatus = (
  deviceID: string,
): Promise<TStatus> => {
  return apiGet(`devices/bitbox02-bootloader/${deviceID}/status`);
};

export const syncStatus = (deviceID: string) => {
  return (
    cb: TSubscriptionCallback<TStatus>
  ) => {
    return subscribeEndpoint(`devices/bitbox02-bootloader/${deviceID}/status`, cb);
  };
};

type TInfo = {
  // Indicates whether the device has any firmware already installed on it.
  // It is considered "erased" if there's no firmware, and it also happens
  // to be the state in which BitBox02 is shipped to customers.
  erased: boolean;
  // Indicates whether the user can install/upgrade firmware.
  canUpgrade: boolean;
};

type TBootloaderErrorResponse = {
  success: false;
  errorMessage?: string;
};

export type TBootloaderResponse = TSuccessResponse | TBootloaderErrorResponse;

type TInfoResponse = (TSuccessResponse & { info: TInfo }) | TBootloaderErrorResponse;

type TShowFirmwareHashResponse = (TSuccessResponse & { enabled: boolean }) | TBootloaderErrorResponse;

export const getInfo = (
  deviceID: string,
): Promise<TInfoResponse> => {
  return apiGet(`devices/bitbox02-bootloader/${deviceID}/info`);
};

export const upgradeFirmware = (
  deviceID: string,
): Promise<TBootloaderResponse> => {
  return apiPost(`devices/bitbox02-bootloader/${deviceID}/upgrade-firmware`);
};

export const reboot = (
  deviceID: string,
): Promise<TBootloaderResponse> => {
  return apiPost(`devices/bitbox02-bootloader/${deviceID}/reboot`);
};

export const screenRotate = (
  deviceID: string,
): Promise<TBootloaderResponse> => {
  return apiPost(`devices/bitbox02-bootloader/${deviceID}/screen-rotate`);
};

export const getShowFirmwareHash = (deviceID: string) => {
  return (): Promise<TShowFirmwareHashResponse> => {
    return apiGet(`devices/bitbox02-bootloader/${deviceID}/show-firmware-hash-enabled`);
  };
};

export const setShowFirmwareHash = (
  deviceID: string,
  enabled: boolean,
): Promise<TBootloaderResponse> => {
  return apiPost(
    `devices/bitbox02-bootloader/${deviceID}/set-firmware-hash-enabled`,
    enabled,
  );
};
