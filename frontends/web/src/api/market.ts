// SPDX-License-Identifier: Apache-2.0

import type { TAccountCode } from './account';
import { apiGet, apiPost } from '@/utils/request';

export const getMarketRegionCodes = (): Promise<string[]> => {
  return apiGet('market/region-codes');
};

export type TPaymentMethod = 'card' | 'bank-transfer' | 'bancontact' | 'sofort';

export type TMarketDeal = {
  fee: number;
  payment?: TPaymentMethod;
  isFast?: boolean;
  isBest?: boolean;
  isHidden?: boolean;
};

export type TVendorName = 'moonpay' | 'pocket' | 'pocket-otc' | 'btcdirect' | 'btcdirect-otc' | 'bitrefill' | 'firefish' | 'swapkit';

export type TMarketDeals = {
  vendorName: TVendorName;
  deals: TMarketDeal[];
};

export type TMarketDealsList = {
  deals: TMarketDeals[];
  success: true;
};

export type TMarketError = {
  success: false;
  errorCode?: 'coinNotSupported' | 'regionNotSupported';
  errorMessage?: string;
};

export type TMarketDealsResponse = TMarketDealsList | TMarketError;

export type TMarketAction = 'buy' | 'sell' | 'spend' | 'swap' | 'otc' | 'loan';

export const getMarketDeals = (
  action: TMarketAction,
  accountCode: TAccountCode,
  region: string,
): Promise<TMarketDealsResponse> => {
  return apiGet(`market/deals/${action}/${accountCode}?region=${region}`);
};

type TMoonpayBuyInfoResponse = {
  success: true;
  url: string;
  address: string;
} | {
  success: false;
  errorMessage: string;
};

export const getMoonpayBuyInfo = (code: TAccountCode) => {
  return (): Promise<TMoonpayBuyInfoResponse> => {
    return apiGet(`market/moonpay/buy-info/${code}`);
  };
};

type TAddressVerificationResponse = {
  success: boolean;
  errorMessage?: string;
  errorCode?: 'addressNotFound' | 'userAbort';
};

export const verifyAddress = (
  address: string,
  accountCode: TAccountCode,
): Promise<TAddressVerificationResponse> => {
  return apiPost('market/pocket/verify-address', { address, accountCode });
};

type TPocketUrlResponse = {
  success: true;
  url: string;
} | {
  success: false;
  errorMessage: string;
};

export const getPocketURL = (action: TMarketAction): Promise<TPocketUrlResponse> => {
  return apiGet(`market/pocket/api-url/${action}`);
};

type TBTCDirectInfoResponse = {
  success: true;
  url: string;
  apiKey: string;
  address?: string;
} | {
  success: false;
  errorMessage: string; // TODO: add 'syncInProgress'
};

export const getBTCDirectInfo = async (action: TMarketAction, code: string): Promise<TBTCDirectInfoResponse> => {
  return apiGet(`market/btcdirect/info/${action}/${code}`);
};

type TBitrefillInfoResponse = {
  success: true;
  url: string;
  widgetUrl: string; // difference?
  ref: string;
  address: string | null;
} | {
  success: false;
  errorMessage: string;
};

export const getBitrefillInfo = (
  action: TMarketAction,
  code: string,
): Promise<TBitrefillInfoResponse> => {
  return apiGet(`market/bitrefill/info/${action}/${code}`);
};

type TFirefishInfoResponse = {
  success: true;
  url: string;
  widgetUrl: string;
  // partnerId: string;
  // ref: string;
  // utm: string;
  // address: string | null;
} | {
  success: false;
  errorMessage: string;
};

export const getFirefishInfo = (
  action: TMarketAction,
  code: string,
): Promise<TFirefishInfoResponse> => {
  console.log(action, code);
  return Promise.resolve({
    success: true,
    url: import.meta.env.PROD ? 'https://bitboxapp.shiftcrypto.io/widgets/firefish/v0/firefish.html' : '/firefish/firefish.html',
    widgetUrl: 'https://widget.firefish.io',
  });
};

export type TMarketVendors = {
  vendors: string[];
};

export const getMarketVendors = (code: TAccountCode) => {
  return (): Promise<TMarketVendors> => {
    return apiGet(`market/vendors/${code}`);
  };
};
