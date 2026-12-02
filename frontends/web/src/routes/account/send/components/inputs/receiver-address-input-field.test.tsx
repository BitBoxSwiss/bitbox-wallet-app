// SPDX-License-Identifier: Apache-2.0

import '../../../../../../__mocks__/i18n';
import { useState } from 'react';
import { act, fireEvent, render, screen, waitFor } from '@testing-library/react';
import { beforeEach, describe, expect, it, vi } from 'vitest';
import { getReceiveAddressList, getStatus, TAccount } from '@/api/account';
import type { TLightningContact } from '@/api/lightning';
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

  // Replacing a picked contact's address must never leave its name beside another destination.
  it.each(['edit', 'paste', 'account'] as const)('clears the picked contact name after %s', async (action) => {
    render(<TestInput contacts={contacts} />);
    fireEvent.keyDown(screen.getByRole('combobox'), { key: 'ArrowDown' });
    fireEvent.click(screen.getByRole('option', { name: /Tomas.*tomas@bitbox.cash/ }));
    fireEvent.blur(screen.getByRole('combobox'));
    const input = screen.getByRole('textbox');
    expect(input).toHaveValue('tomas@bitbox.cash');
    expect(screen.getByText('Tomas')).toBeInTheDocument();

    if (action === 'edit') {
      fireEvent.input(input, { target: { value: 'edited-address' } });
    } else if (action === 'paste') {
      fireEvent.click(getActionButton('paste'));
    } else {
      await selectAccount();
    }

    const expectedAddress = action === 'edit' ? 'edited-address' : action === 'paste' ? 'pasted-address' : 'account-address';
    await waitFor(() => expect(input).toHaveValue(expectedAddress));
    fireEvent.blur(screen.getByRole('combobox'));
    fireEvent.blur(input);
    expect(screen.queryByText('Tomas')).not.toBeInTheDocument();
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
