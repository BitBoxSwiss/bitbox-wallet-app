// SPDX-License-Identifier: Apache-2.0

import '../../../../../__mocks__/i18n';
import { render, screen, waitFor } from '@testing-library/react';
import { beforeEach, describe, expect, it, vi } from 'vitest';
import { getLightningContacts, type TLightningLNURLPay } from '@/api/lightning';
import { LNURLPayRecipientDetails } from './payment-input-details';

vi.mock('@/i18n/i18n');
vi.mock('@/api/lightning', async (importOriginal) => {
  const actual = await importOriginal<typeof import('@/api/lightning')>();
  return {
    ...actual,
    getLightningContacts: vi.fn(),
  };
});

const lnurlPay: TLightningLNURLPay = {
  input: 'lightning:ALICE@example.com',
  address: 'ALICE@example.com',
  domain: 'example.com',
  minAmountSat: 1,
  maxAmountSat: 1000,
};

describe('LNURLPayRecipientDetails', () => {
  beforeEach(() => {
    vi.clearAllMocks();
    vi.mocked(getLightningContacts).mockResolvedValue({
      success: true,
      data: { contacts: [], matchingContactID: null },
    });
  });

  // The backend's matching ID supplies the name while the parsed payment address remains visible.
  it('uses the matched contact name for the parsed Lightning address', async () => {
    vi.mocked(getLightningContacts).mockResolvedValue({
      success: true,
      data: {
        contacts: [
          { id: 'other', name: 'Other contact', address: 'other@example.com' },
          { id: 'alice', name: 'Alice', address: 'alice@example.com' },
        ],
        matchingContactID: 'alice',
      },
    });

    render(<LNURLPayRecipientDetails lnurlPay={lnurlPay} />);

    expect(await screen.findByText('Alice')).toBeInTheDocument();
    expect(screen.getByText('ALICE@example.com')).toBeInTheDocument();
    expect(screen.queryByText('Other contact')).not.toBeInTheDocument();
    expect(getLightningContacts).toHaveBeenCalledWith('ALICE@example.com');
  });

  // An unnamed contact must not duplicate the address or replace it with an empty label.
  it('shows an unnamed contact address once', async () => {
    vi.mocked(getLightningContacts).mockResolvedValue({
      success: true,
      data: {
        contacts: [{ id: 'alice', name: '', address: 'alice@example.com' }],
        matchingContactID: 'alice',
      },
    });

    render(<LNURLPayRecipientDetails lnurlPay={lnurlPay} />);

    await waitFor(() => expect(getLightningContacts).toHaveBeenCalledWith('ALICE@example.com'));
    expect(screen.getAllByText('ALICE@example.com')).toHaveLength(1);
  });

  // A contact lookup failure must leave the payment destination available for review.
  it('keeps the address visible when contacts cannot be loaded', async () => {
    vi.mocked(getLightningContacts).mockRejectedValue(new Error('Contacts unavailable'));

    render(<LNURLPayRecipientDetails lnurlPay={lnurlPay} />);

    await waitFor(() => expect(getLightningContacts).toHaveBeenCalledWith('ALICE@example.com'));
    expect(screen.getByText('ALICE@example.com')).toBeInTheDocument();
  });

  // A generic LNURL destination has no address to match and must retain its domain fallback.
  it('shows the domain without looking up a contact when the address is absent', () => {
    render(<LNURLPayRecipientDetails lnurlPay={{ ...lnurlPay, address: undefined }} />);

    expect(screen.getByText('example.com')).toBeInTheDocument();
    expect(getLightningContacts).not.toHaveBeenCalled();
  });
});
