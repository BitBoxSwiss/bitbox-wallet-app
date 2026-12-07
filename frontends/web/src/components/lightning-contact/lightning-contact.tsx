// SPDX-License-Identifier: Apache-2.0

import styles from './lightning-contact.module.css';

type TProps = {
  name?: string;
  address: string;
  truncate?: boolean;
};

export const LightningContact = ({ name, address, truncate = false }: TProps) => (
  <span className={`${styles.contact || ''} ${truncate ? styles.truncate || '' : ''}`}>
    <span className={styles.name}>{name || address}</span>
    {name && (
      <>
        {' '}
        <span className={styles.address}>{address}</span>
      </>
    )}
  </span>
);
