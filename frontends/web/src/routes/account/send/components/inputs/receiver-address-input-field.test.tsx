// SPDX-License-Identifier: Apache-2.0

import '../../../../../../__mocks__/i18n';
import { useState } from 'react';
import { act, fireEvent, render, screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { beforeEach, describe, expect, it, vi } from 'vitest';
import { getReceiveAddressList, getStatus, TAccount } from '@/api/account';
import { getLightningContacts, type TLightningContact } from '@/api/lightning';
import { ReceiverAddressInputField } from './receiver-address-input-field';

vi.mock('@/i18n/i18n');
vi.mock('@/api/account', () => ({
  getReceiveAddressList: vi.fn(),
  getStatus: vi.fn(),
}));
vi.mock('@/api/accountsync', () => ({
  statusChanged: vi.fn(() => vi.fn()),
  syncdone: vi.fn(() => vi.fn()),
}));
vi.mock('@/api/lightning', () => ({ getLightningContacts: vi.fn() }));
vi.mock('@/components/dialog/firmware-upgrade-required-dialog', () => ({
  FirmwareUpgradeRequiredDialog: () => null,
}));

const account: TAccount = {
  code: 'btc-account',
  name: 'Bitcoin account',
  coinCode: 'btc',
  coinUnit: 'BTC',
  coinName: 'Bitcoin',
  active: true,
  isToken: false,
  blockExplorerTxPrefix: '',
  keystore: {
    rootFingerprint: 'fingerprint',
    name: 'BitBox02',
    connected: true,
    watchonly: false,
    lastConnected: '',
  },
};
const accounts = [account];
const contacts: TLightningContact[] = [{ id: 'tomas', name: 'Tomas', address: 'tomas@bitbox.cash' }];
const receiveAddresses = {
  success: true,
  addresses: [{
    scriptType: 'p2wpkh',
    addresses: [{ address: 'account-address', addressID: '0', displayAddress: 'account-address' }],
  }],
} satisfies Awaited<ReturnType<ReturnType<typeof getReceiveAddressList>>>;
const readClipboard = vi.fn<() => Promise<string>>();
const onAccountChange = vi.fn();
const onScanQR = vi.fn<(onReset?: () => void) => void>();

const TestInput = ({ contacts }: { contacts?: TLightningContact[] }) => {
  const [address, setAddress] = useState('');
  return (
    <ReceiverAddressInputField
      accounts={accounts}
      contacts={contacts}
      inputLabel="Recipient address"
      inputPlaceholder="Address"
      onAccountChange={onAccountChange}
      onInputChange={setAddress}
      onScanQR={onScanQR}
      recipientAddress={address}
      requireSendToSelfSupport={false}
    />
  );
};

const selectAccount = async () => {
  fireEvent.keyDown(screen.getByRole('combobox'), { key: 'ArrowDown' });
  await waitFor(() => expect(screen.getByRole('option', { name: /Bitcoin account/ })).toHaveAttribute('aria-disabled', 'false'));
  fireEvent.click(screen.getByRole('option', { name: /Bitcoin account/ }));
};

const selectContact = async () => {
  fireEvent.keyDown(screen.getByRole('combobox'), { key: 'ArrowDown' });
  fireEvent.click(await screen.findByRole('option', { name: /Tomas.*tomas@bitbox.cash/ }));
};

const expectReset = () => {
  expect(screen.getByText('send.sendToAccount.placeholder')).toBeInTheDocument();
  expect(screen.getByRole('textbox')).not.toHaveAttribute('readonly');
  expect(screen.queryByRole('button', { name: 'generic.reset' })).not.toBeInTheDocument();
  expect(onAccountChange).toHaveBeenLastCalledWith(null);
};

const getActionButton = (action: 'scan' | 'paste') => {
  const button = screen.getAllByRole('button', { name: '' })[action === 'scan' ? 0 : 1];
  if (!button) {
    throw new Error(`Missing ${action} button`);
  }
  return button;
};

describe('ReceiverAddressInputField', () => {
  beforeEach(() => {
    vi.clearAllMocks();
    Object.defineProperty(navigator, 'clipboard', {
      configurable: true,
      value: { readText: readClipboard },
    });
    readClipboard.mockResolvedValue('  pasted-address  ');
    vi.mocked(getStatus).mockResolvedValue({
      disabled: false, synced: true, fatalError: false, offlineError: null,
    });
    vi.mocked(getReceiveAddressList).mockReturnValue(() => Promise.resolve(receiveAddresses));
  });

  // Picker data supplies the name without requests; focus preserves it and editing clears it.
  it('displays the contact identity and restores the raw address when editing', async () => {
    const user = userEvent.setup();
    render(<TestInput contacts={contacts} />);
    await user.click(screen.getByRole('combobox'));
    await user.click(await screen.findByRole('option', { name: /Tomas.*tomas@bitbox.cash/ }));

    await waitFor(() => expect(screen.getByRole('textbox')).toHaveValue('tomas@bitbox.cash'));
    expect(await screen.findByText('Tomas')).toBeInTheDocument();
    const input = screen.getByRole('textbox');
    expect(input).toHaveValue('tomas@bitbox.cash');
    expect(input).not.toHaveAttribute('readonly');
    expect(onAccountChange).toHaveBeenLastCalledWith(null);
    expect(getLightningContacts).not.toHaveBeenCalled();

    await user.click(input);
    expect(input).toHaveFocus();
    expect(input).toHaveValue('tomas@bitbox.cash');
    fireEvent.blur(input);
    expect(screen.getByText('Tomas')).toBeInTheDocument();
    fireEvent.input(input, { target: { value: 'someone@bitbox.cash' } });
    fireEvent.blur(input);

    expect(getLightningContacts).not.toHaveBeenCalled();
    expect(input).toHaveValue('someone@bitbox.cash');
    expect(screen.queryByText('Tomas')).not.toBeInTheDocument();
  });

  // Pasting replaces the explicit selection, even when the pasted address is the same.
  it('clears the selected name when pasting without looking up the address', async () => {
    readClipboard.mockResolvedValueOnce('  tomas@bitbox.cash  ');
    render(<TestInput contacts={contacts} />);
    await selectContact();
    expect(screen.getByText('Tomas')).toBeInTheDocument();

    fireEvent.blur(screen.getByRole('combobox'));
    await act(async () => fireEvent.click(getActionButton('paste')));

    expect(readClipboard).toHaveBeenCalledOnce();
    await waitFor(() => expect(screen.queryByText('Tomas')).not.toBeInTheDocument());
    expect(getLightningContacts).not.toHaveBeenCalled();
    expect(screen.getByRole('textbox')).toHaveValue('tomas@bitbox.cash');
    expect(screen.getByRole('textbox')).not.toHaveAttribute('readonly');
  });

  // Typing addresses, invoices, or LNURLs must not trigger per-keystroke contact requests.
  it.each(['tomas@bitbox.cash', 'lnbc1invoice', 'lnurl1payment'])('does not look up typed payment input %s', async (value) => {
    const user = userEvent.setup();
    render(<TestInput contacts={contacts} />);

    await user.type(screen.getByRole('textbox'), value);
    fireEvent.blur(screen.getByRole('textbox'));

    expect(screen.getByRole('textbox')).toHaveValue(value);
    expect(screen.queryByText('Tomas')).not.toBeInTheDocument();
    expect(getLightningContacts).not.toHaveBeenCalled();
  });

  // A successful account selection replaces the previously selected contact's presentation.
  it('clears the contact name when choosing an account', async () => {
    render(<TestInput contacts={contacts} />);
    await selectContact();

    await selectAccount();

    await waitFor(() => expect(screen.getByRole('textbox')).toHaveValue('account-address'));
    expect(screen.queryByText('Tomas')).not.toBeInTheDocument();
    expect(screen.getByRole('textbox')).toHaveAttribute('readonly');
    expect(getLightningContacts).not.toHaveBeenCalled();
  });

  // Choosing a contact invalidates an older account request so its response cannot replace it.
  it('keeps the picked contact when a pending account address arrives', async () => {
    let resolveAddresses: (value: typeof receiveAddresses) => void = () => {};
    const getAddresses = vi.fn(() => new Promise<typeof receiveAddresses>(resolve => {
      resolveAddresses = resolve;
    }));
    vi.mocked(getReceiveAddressList).mockReturnValue(getAddresses);
    render(<TestInput contacts={contacts} />);
    await selectAccount();
    await waitFor(() => expect(getAddresses).toHaveBeenCalledOnce());

    await selectContact();
    await act(async () => resolveAddresses(receiveAddresses));

    expect(screen.getByRole('textbox')).toHaveValue('tomas@bitbox.cash');
    expect(screen.getByText('Tomas')).toBeInTheDocument();
    expect(screen.getByRole('textbox')).not.toHaveAttribute('readonly');
    expect(onAccountChange).toHaveBeenLastCalledWith(null);
    expect(getLightningContacts).not.toHaveBeenCalled();
  });

  // Pasting a new address clears the selected account and restores address editing.
  it('resets the selected account and makes the pasted address editable', async () => {
    render(<TestInput />);
    await selectAccount();
    await waitFor(() => expect(screen.getByRole('textbox')).toHaveValue('account-address'));
    expect(screen.getByRole('textbox')).toHaveAttribute('readonly');
    expect(onAccountChange).toHaveBeenLastCalledWith(account);

    fireEvent.click(getActionButton('paste'));

    await waitFor(() => expect(screen.getByRole('textbox')).toHaveValue('pasted-address'));
    expectReset();
    fireEvent.input(screen.getByRole('textbox'), { target: { value: 'edited-address' } });
    expect(screen.getByRole('textbox')).toHaveValue('edited-address');
  });

  // Opening the scanner preserves the selection; only its result handler resets it.
  it('keeps the selected account until the scanner applies a result', async () => {
    render(<TestInput />);
    await selectAccount();
    await waitFor(() => expect(screen.getByRole('textbox')).toHaveValue('account-address'));

    fireEvent.click(getActionButton('scan'));

    expect(onScanQR).toHaveBeenCalledOnce();
    expect(screen.getByRole('textbox')).toHaveValue('account-address');
    expect(screen.getByRole('textbox')).toHaveAttribute('readonly');
    expect(onAccountChange).toHaveBeenLastCalledWith(account);

    act(() => onScanQR.mock.calls[0]?.[0]?.());

    expect(screen.getByRole('textbox')).toHaveValue('');
    expectReset();
  });

  // Empty or unreadable clipboard content must preserve the existing selection.
  it.each(['empty', 'failed'])('keeps the account selected when paste is %s', async (result) => {
    render(<TestInput />);
    await selectAccount();
    await waitFor(() => expect(screen.getByRole('textbox')).toHaveValue('account-address'));
    if (result === 'empty') {
      readClipboard.mockResolvedValueOnce('   ');
    } else {
      readClipboard.mockRejectedValueOnce(new Error('Clipboard unavailable'));
    }

    await act(async () => fireEvent.click(getActionButton('paste')));

    expect(readClipboard).toHaveBeenCalledOnce();
    expect(screen.getByRole('textbox')).toHaveValue('account-address');
    expect(screen.getByRole('textbox')).toHaveAttribute('readonly');
    expect(screen.getByRole('button', { name: 'generic.reset' })).toBeInTheDocument();
    expect(onAccountChange).toHaveBeenLastCalledWith(account);
  });

  // Late lookups must not restore a selection after a scan result, paste, or explicit reset.
  it.each(['scan', 'paste', 'reset'] as const)('ignores a pending account address after %s', async (action) => {
    render(<TestInput />);
    if (action === 'reset') {
      await selectAccount();
      await waitFor(() => expect(screen.getByRole('textbox')).toHaveValue('account-address'));
    }
    let resolveAddresses: (value: typeof receiveAddresses) => void = () => {};
    const getAddresses = vi.fn(() => new Promise<typeof receiveAddresses>(resolve => {
      resolveAddresses = resolve;
    }));
    vi.mocked(getReceiveAddressList).mockReturnValue(getAddresses);
    await selectAccount();
    await waitFor(() => expect(getAddresses).toHaveBeenCalledOnce());

    if (action === 'reset') {
      fireEvent.click(screen.getByRole('button', { name: 'generic.reset' }));
    } else {
      await act(async () => fireEvent.click(getActionButton(action)));
      if (action === 'scan') {
        act(() => onScanQR.mock.calls[0]?.[0]?.());
      }
    }
    await act(async () => resolveAddresses(receiveAddresses));

    expect(screen.getByRole('textbox')).toHaveValue(action === 'paste' ? 'pasted-address' : '');
    expectReset();
  });
});
