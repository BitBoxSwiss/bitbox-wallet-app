// SPDX-License-Identifier: Apache-2.0

import i18n from '../../../../__mocks__/i18n';
import { render, screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { expect, it, vi } from 'vitest';
import { Route } from 'wouter';
import { exportAccount } from '@/api/account';
import { alertUser } from '@/components/alert/Alert';
import { BackButtonProvider } from '@/contexts/BackButtonContext';
import en from '@/locales/en/app.json';
import { MemoryRouter } from '@/utils/test-helpers';
import { Info } from './info';

vi.mock('@/contexts/app-state-context', () => ({
  useAppState: () => ({ activeAccounts: [{ code: 'btc-account', coinCode: 'btc' }] }),
}));
vi.mock('@/api/account', () => ({
  getStatus: async () => ({ synced: true, fatalError: false, offlineError: null }),
  getTransactionList: async () => ({ success: true, list: [{}] }),
  exportAccount: vi.fn(),
}));
vi.mock('@/api/accountsync');
vi.mock('@/components/alert/Alert', () => ({ alertUser: vi.fn() }));

i18n.addResourceBundle('en', 'translation', en);

// A synced account can still be waiting for proofs. Explain why the export was blocked
// without displaying the backend error code.
it('explains incomplete verification when exporting a synced account', async () => {
  vi.mocked(exportAccount).mockResolvedValue({
    success: false,
    errorCode: 'transactionVerificationIncomplete',
    errorMessage: 'transactionVerificationIncomplete',
  });
  const user = userEvent.setup();
  render(
    <MemoryRouter initialEntries={['/account/btc-account/info']}>
      <BackButtonProvider>
        <Route path="/account/:code/info" component={Info} />
      </BackButtonProvider>
    </MemoryRouter>
  );
  await user.click(await screen.findByRole('button', { name: en.accountInfo.exportTransactions }));
  await waitFor(() => expect(alertUser).toHaveBeenCalledWith(en.accountInfo.exportTransactionsVerificationIncomplete));
});
