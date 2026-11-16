# AntSpace

[![Test](https://github.com/ravenmk2/antspace/actions/workflows/test.yml/badge.svg)](https://github.com/ravenmk2/antspace/actions/workflows/test.yml) [![Release](https://img.shields.io/github/v/release/ravenmk2/antspace)](https://github.com/ravenmk2/antspace/releases) [![License](https://img.shields.io/github/license/ravenmk2/antspace)](LICENSE)

AI Native Team Collaboration & Development Platform

## Quick Start

Prepare an empty MySQL 8.x database (8.0.17 or later) and a database user, then run:

```sh
docker run -d \
  --name antspace \
  --restart unless-stopped \
  -p 8080:8080 \
  -e ANTSPACE_PUBLIC_URL=http://localhost:8080 \
  -v antspace-data:/app/data \
  ghcr.io/ravenmk2/antspace:dev
```

Open [http://localhost:8080](http://localhost:8080) and complete the installation wizard.

For remote access, replace `localhost` in `ANTSPACE_PUBLIC_URL` with your server IP or domain. Application data is persisted in the `antspace-data` volume.
