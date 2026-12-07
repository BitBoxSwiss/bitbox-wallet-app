# SPDX-License-Identifier: Apache-2.0
# Both release signing and verification use this amd64 toolchain. The snapshot
# also pins NSIS's stubs, include files and plug-ins, not just makensis.
FROM python:3.12-slim-trixie@sha256:4a68d3169325c47e1bafbb86425220f03fbdff6f079a419e8d39407183288217
ADD --chmod=0644 --checksum=sha256:0fef4c11fde986d04134bd59d9bb241226170c84fd14c5285811ca27ee0c6dbc https://github.com/ebourg/jsign/releases/download/7.6/jsign_7.6_all.deb /tmp/jsign.deb
RUN rm /etc/apt/sources.list.d/debian.sources \
    && echo 'deb [check-valid-until=no] https://snapshot.debian.org/archive/debian/20261125T000000Z/ trixie main' > /etc/apt/sources.list \
    && echo 'deb [check-valid-until=no] https://snapshot.debian.org/archive/debian-security/20261125T000000Z/ trixie-security main' >> /etc/apt/sources.list \
    && apt-get update \
    && apt-get install -y --no-install-recommends git nsis osslsigncode xz-utils openssl /tmp/jsign.deb \
    && rm -rf /var/lib/apt/lists/* /tmp/jsign.deb
# 26.02 fixes extraction of WriteUninstaller after NSIS 3.10+ plug-in calls:
# https://sourceforge.net/p/sevenzip/bugs/2676/
ADD --checksum=sha256:41aaba7b1235304ab5aa0624530c67ae829496cd29e875925271efdccc28c03e https://www.7-zip.org/a/7z2602-linux-x64.tar.xz /tmp/7zip.tar.xz
RUN mkdir /opt/7zip && tar -xJf /tmp/7zip.tar.xz -C /opt/7zip \
    && ln -s /opt/7zip/7zz /usr/local/bin/7z && rm /tmp/7zip.tar.xz
COPY --chmod=0644 requirements.txt /tmp/requirements.txt
RUN python3 -m venv /opt/packaging \
    && /opt/packaging/bin/pip install --no-cache-dir --require-hashes -r /tmp/requirements.txt \
    && rm /tmp/requirements.txt
COPY --chmod=0644 Dockerfile requirements.txt /opt/bitbox-packaging/
RUN chmod 755 /opt/bitbox-packaging
ENV PATH="/opt/packaging/bin:${PATH}" LANG=C.UTF-8 LC_ALL=C.UTF-8 TZ=UTC
WORKDIR /work
