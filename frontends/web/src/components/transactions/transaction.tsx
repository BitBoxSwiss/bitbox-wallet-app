// SPDX-License-Identifier: Apache-2.0

import { Trans, useTranslation } from 'react-i18next';
import type { TAmountWithConversions, TTransactionStatus, TTransactionType, TTransaction } from '@/api/account';
import { useMediaQuery } from '@/hooks/mediaquery';
import { Loupe } from '@/components/icon/icon';
import { parseTimeLong, parseTimeShort } from '@/utils/date';
import { Badge } from '@/components/badge/badge';
import { ProgressRing } from '@/components/progressRing/progressRing';
import { AmountWithUnit } from '../amount/amount-with-unit';
import { ConversionAmount } from '@/components/amount/conversion-amount';
import { Arrow } from './components/arrows';
import { getTxSign } from '@/utils/transaction';
import styles from './transaction.module.css';

type TTransactionProps = TTransaction & {
  onShowDetail: (internalID: TTransaction['internalID']) => void;
  statusProgress?: number;
  statusText?: string;
  statusTextShort?: string;
};

export const Transaction = ({
  addresses,
  amountAtTime,
  deductedAmountAtTime,
  onShowDetail,
  internalID,
  note,
  numConfirmations,
  numConfirmationsComplete,
  status,
  verificationFailed,
  statusProgress,
  statusText,
  statusTextShort,
  time,
  type,
}: TTransactionProps) => {
  const isMobile = useMediaQuery('(max-width: 768px)');

  return (
    <section className={styles.tx}
      onClick={() => {
        if (isMobile) {
          onShowDetail(internalID);
        }
      }}
    >
      <div className={styles.txContent} data-testid="transaction" data-tx-type={type}>
        <span className={styles.txIcon}>
          <Arrow status={status} type={type} />
        </span>
        <Status
          addresses={addresses}
          amount={amountAtTime}
          note={note}
          numConfirmations={numConfirmations}
          numConfirmationsComplete={numConfirmationsComplete}
          status={status}
          verificationFailed={verificationFailed}
          statusProgress={statusProgress}
          statusText={statusText}
          statusTextShort={statusTextShort}
          time={time}
          type={type}
        />
        <Amounts
          amount={amountAtTime}
          deductedAmount={deductedAmountAtTime}
          type={type}
        />
        <button
          className={styles.txShowDetailBtn}
          onClick={() => !isMobile && onShowDetail(internalID)}
          type="button"
          data-testid="tx-details-button">
          <Loupe className={styles.iconLoupe} data-testid="tx-details"/>
        </button>
      </div>
    </section>
  );
};

type TStatus = {
  verificationFailed?: boolean;
  addresses: string[];
  amount: TAmountWithConversions;
  note?: TTransaction['note'];
  numConfirmations: number;
  numConfirmationsComplete: number;
  status: TTransactionStatus;
  statusProgress?: number;
  statusText?: string;
  statusTextShort?: string;
  time?: string | null;
  type: TTransactionType;
};

const Status = ({
  addresses,
  amount,
  note,
  numConfirmations,
  numConfirmationsComplete,
  status,
  verificationFailed,
  statusProgress,
  statusText,
  statusTextShort,
  time,
  type,
}: TStatus) => {
  const { t } = useTranslation();
  const customStatus = statusText !== undefined;
  const defaultProgress = numConfirmations < numConfirmationsComplete ? (numConfirmations / numConfirmationsComplete) * 100 : 100;
  const progress = statusProgress ?? defaultProgress;
  const isFailed = status === 'failed';
  const isComplete = (
    customStatus
      ? status === 'complete'
      : numConfirmations >= numConfirmationsComplete
  );
  const showStatus = (
    customStatus
    || isFailed
    || !isComplete
    || numConfirmations < numConfirmationsComplete
  );
  const showProgressRing = !isFailed && (!customStatus || statusProgress !== undefined);

  return (
    <span className={styles.txInfoColumn}>
      <span className={styles.txNote}>
        {note ? (
          <span className={styles.txNoteText}>
            {note}
          </span>
        ) : (
          <Addresses
            addresses={addresses}
            amount={amount}
            status={status}
            type={type}
          />
        )}
      </span>
      {verificationFailed && <span><Badge type="warning">{t('transaction.notVerified')}</Badge></span>}
      {!verificationFailed && showStatus && (
        <span className={styles.txProgress}>
          <span className={styles.txProgressTextLong}>
            {statusText ?? t(`transaction.status.${status}`, {
              context: type
            })}
          </span>
          <span className={styles.txProgressTextShort}>
            {statusTextShort ?? t(`transaction.statusShort.${status}`, {
              context: type
            })}
          </span>
          {showProgressRing && (
            <ProgressRing
              className={styles.iconProgress}
              width={18}
              value={progress}
              isComplete={isComplete}
            />
          )}
        </span>
      )}
      {' '}
      {!verificationFailed && isComplete && !showStatus && time && (
        <Date time={time} />
      )}
    </span>
  );
};

type TAmountsProps = {
  amount: TAmountWithConversions;
  deductedAmount: TAmountWithConversions;
  type: TTransactionType;
};

const Amounts = ({
  amount,
  deductedAmount,
  type,
}: TAmountsProps) => {
  const txTypeClass = `txAmount-${type}`;
  const recv = type === 'receive';
  const displayAmount = recv ? amount : deductedAmount;

  return (
    <span
      className={`
      ${styles.txAmountsColumn || ''}
      ${styles[txTypeClass] || ''}
    `}
      data-testid="tx-amounts"
    >
      <span className={styles.txAmount}>
        {displayAmount.amount !== '0' && getTxSign(type)}
        <AmountWithUnit
          amount={displayAmount}
          maxDecimals={9}
          unitClassName={styles.txUnit}
        />
      </span>
      <ConversionAmount amount={amount} deductedAmount={deductedAmount} type={type} />
    </span>
  );
};

type TDateProps = {
  time: string | null;
};

type TAddressListProps = {
  values: string[];
};

const AddressList = ({ values }: TAddressListProps) => (
  <span className={styles.addresses}>
    {values[0]}
    {values.length > 1 && (
      <span>
        {' '}
        (+{values.length - 1})
      </span>
    )}
  </span>
);

const Date = ({
  time,
}: TDateProps) => {
  const { i18n } = useTranslation();
  if (!time) {
    return '---';
  }
  return (
    <span className={styles.txDate}>
      <span className={styles.txDateShort}>
        {parseTimeShort(time, i18n.language)}
      </span>
      <span className={styles.txDateLong}>
        {parseTimeLong(time, i18n.language)}
      </span>
    </span>
  );
};

type TAddresses = {
  addresses: TTransaction['addresses'];
  amount: TAmountWithConversions;
  status: TTransactionStatus;
  type: TTransactionType;
};

const Addresses = ({
  addresses,
  amount,
  status,
  type,
}: TAddresses) => {
  const { t } = useTranslation();
  const isMobile = useMediaQuery('(max-width: 768px)');

  if (type === 'send_to_self') {
    if (isMobile) {
      return (
        <span className={styles.txNoteWithAddress}>
          <span className={styles.txType}>
            {t('generic.sent')}
          </span>
          {' '}
          <AddressList values={addresses} />
        </span>
      );
    }
    const labelKey = (
      status === 'failed'
        ? 'transaction.tx.send_to_self_failed'
        : 'transaction.tx.send_to_self'
    );
    return (
      <span className={styles.txNoteWithAddress}>
        <span className={styles.txType}>
          <Trans
            i18nKey={labelKey}
            components={{
              amount: (
                <AmountWithUnit
                  amount={amount}
                  maxDecimals={9}
                  unitClassName={styles.txUnit}
                />
              ),
            }}
          />
        </span>
        {' '}
        <AddressList values={addresses} />
      </span>
    );
  }

  const label = (
    isMobile
      ? (type === 'receive' ? t('generic.received') : t('generic.sent'))
      : (type === 'receive'
        ? t('transaction.tx.receive', { context: status })
        : t('transaction.tx.send', { context: status })
      )
  );

  return (
    <span className={styles.txNoteWithAddress}>
      <span className={styles.txType}>
        {label}
      </span>
      {' '}
      <AddressList values={addresses} />
    </span>
  );
};
