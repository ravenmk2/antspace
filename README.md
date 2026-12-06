# AntSpace

[![Test](https://github.com/ravenmk2/antspace/actions/workflows/test.yml/badge.svg)](https://github.com/ravenmk2/antspace/actions/workflows/test.yml) [![Release](https://img.shields.io/github/v/release/ravenmk2/antspace)](https://github.com/ravenmk2/antspace/releases) [![License](https://img.shields.io/github/license/ravenmk2/antspace)](LICENSE)

AI Native Team Collaboration & Development Platform

Native releases are available for Linux and Windows on AMD64 and ARM64.

## Quick Start

Prepare an empty MySQL 8.x database (8.0.17 or later) and a database user. Create `config.toml` in your working directory:

```toml
[server]
listen = "0.0.0.0:8080"
public_url = "http://localhost:8080"

[database]
host = "mysql.example.internal"
port = 3306
name = "antspace"
username = "antspace"
password = "your-database-password"
tls_mode = "disabled"
```

Replace the database settings with your actual connection details. The database host must be reachable from inside the container. For TLS, optional sandbox, and custom installation password settings, see [config.example.toml](conf/config.example.toml).

Start AntSpace with the configuration mounted read-only and a persistent data volume:

```sh
docker run -d \
  --name antspace \
  --restart unless-stopped \
  -p 8080:8080 \
  -v "$PWD/config.toml:/app/conf/config.toml:ro" \
  -v antspace-data:/app/data \
  ghcr.io/ravenmk2/antspace:dev
```

After the container starts, read the initial installation password:

```sh
docker exec antspace cat /app/data/install-password
```

Open [http://localhost:8080](http://localhost:8080) and use this password to complete the installation wizard and create the founder account. The password file is removed after installation.

For remote access, set `public_url` to your server's public HTTP(S) origin before starting AntSpace. Application data is persisted in the `antspace-data` volume.
