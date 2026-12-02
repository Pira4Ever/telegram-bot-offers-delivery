# 🛒 Telegram Bot de Ofertas de Mercado

Bot em Go que coleta automaticamente os encartes promocionais (PDFs e imagens) de vários supermercados, converte-os em imagens e os publica em um canal do Telegram.

![Go](https://img.shields.io/badge/Go-1.24+-00ADD8?logo=go&logoColor=white)
![PostgreSQL](https://img.shields.io/badge/PostgreSQL-database-4169E1?logo=postgresql&logoColor=white)
![Docker](https://img.shields.io/badge/Docker-ready-2496ED?logo=docker&logoColor=white)
![License](https://img.shields.io/badge/license-GPL--3.0-blue)

## ✨ Funcionalidades

- Coleta os encartes semanais de:
  - **Roldão Atacadista**
  - **Supermercados Pague Menos**
  - **Delta Supermercados**
  - **Supermercados São Vicente**
  - **Tenda Atacadista**
  - **São Roque Supermercados**
  - **Max Atacadista**
- Detecta se o encarte é novo calculando o hash (SHA-256) do arquivo e consultando o PostgreSQL, evitando envios duplicados.
- Converte PDFs em imagens PNG com o `pdftoppm`.
- Envia as imagens ao canal em grupos de até 10 por mensagem.
- Envia um relatório resumido ao administrador pelo Telegram.

## 🧠 Como funciona

1. **Coleta:** cada função `scrap<Supermercado>()` busca o link do encarte atual no site da rede.
2. **Download e hash:** o encarte é baixado e seu hash SHA-256 é calculado. Se o hash ainda não estiver no banco, o arquivo é salvo e registrado.
3. **PDF → imagem:** o `pdftoppm` converte os PDFs em PNGs.
4. **Envio:** as imagens são enviadas ao canal em lotes de até 10, via Bot API do Telegram.
5. **Relatório:** o administrador recebe um resumo dos mercados que tiveram ofertas novas.

## 🗂️ Estrutura do projeto

```
.
├── db/                  # Código gerado pelo sqlc
├── main.go              # Lógica principal do bot
├── schema.sql           # Schema do banco de dados
├── query.sql            # Queries usadas pelo sqlc
├── sqlc.yaml            # Configuração do sqlc
├── Dockerfile           # Build multi-stage (Go → Alpine)
├── docker-compose.yml   # Orquestração com Docker Compose
├── go.mod / go.sum      # Dependências Go
└── LICENSE.md           # GPL-3.0
```

Durante a execução, as imagens são armazenadas temporariamente antes do envio:

```
tmp/
└── <Mercado>/
    └── <timestamp>/
        ├── page-1.png
        ├── page-2.png
        └── ...
```

## 🛠️ Requisitos

- Go 1.24+ (conforme o `go.mod`)
- PostgreSQL
- Token de um bot do Telegram (crie um com o [@BotFather](https://t.me/BotFather))
- `pdftoppm` instalado (pacote `poppler-utils`)

### Variáveis de ambiente

| Variável             | Descrição                                                     |
| -------------------- | ------------------------------------------------------------- |
| `DATABASE_URL`       | String de conexão com o PostgreSQL                            |
| `TELEGRAM_BOT_TOKEN` | Token da API de Bots do Telegram                              |
| `CHANNEL_ID`         | ID do canal do Telegram onde as ofertas serão publicadas      |
| `ADMIN_CHAT_ID`      | ID do usuário do Telegram que receberá o relatório            |

## 🚀 Instalação e execução

### Executando localmente

1. Clone o repositório:

   ```bash
   git clone https://github.com/Pira4Ever/telegram-bot-offers-delivery.git
   cd telegram-bot-offers-delivery
   ```

2. Instale as dependências:

   ```bash
   go mod tidy
   ```

3. Crie a tabela no banco (veja [Banco de dados](#-banco-de-dados)) e defina as variáveis de ambiente:

   ```bash
   export DATABASE_URL=postgres://user:pass@localhost:5432/dbname
   export TELEGRAM_BOT_TOKEN=123456:ABC-DEF1234ghIkl-zyx57W2v1u123ew11
   export CHANNEL_ID=-1001234567890
   export ADMIN_CHAT_ID=123456789
   ```

4. Execute o bot:

   ```bash
   go run main.go
   ```

### Executando com Docker

O `Dockerfile` usa build multi-stage: compila o binário em uma imagem Go e o copia para uma imagem Alpine enxuta, que já inclui `ca-certificates` e `poppler-utils`.

```bash
docker build -t mercado-telegram .
docker run --rm \
  -e DATABASE_URL=postgres://user:pass@host:5432/dbname \
  -e TELEGRAM_BOT_TOKEN=... \
  -e CHANNEL_ID=... \
  -e ADMIN_CHAT_ID=... \
  mercado-telegram
```

O repositório também inclui um `docker-compose.yml`. Para usá-lo, confira no arquivo quais variáveis ele espera:

```bash
docker compose up -d --build
```

## 🧪 Banco de dados

O código de acesso ao banco é gerado com o [sqlc](https://sqlc.dev/) a partir de `schema.sql` e `query.sql`, e o resultado já está versionado na pasta `db/`. Só é preciso rodar o sqlc novamente se você alterar o schema ou as queries:

```bash
sqlc generate
```

A tabela `tabloides` deve conter, no mínimo:

```sql
CREATE TABLE tabloides (
  id CHAR(64) PRIMARY KEY,
  mercado VARCHAR(50) NOT NULL,
  created_at TIMESTAMPTZ DEFAULT NOW(),
  protected BOOLEAN DEFAULT FALSE
);
```

## 🔄 Automação (cron)

Para rodar o bot periodicamente, agende-o com o cron. Exemplo, todos os dias às 9h:

```cron
0 9 * * * /usr/local/go/bin/go run /caminho/para/main.go >> /var/log/market-bot.log 2>&1
```

## ⚠️ Observações

- Garanta que o bot tenha permissão de postar no canal (adicione-o como administrador).
- Se estiver atrás de um proxy, ajuste o cliente HTTP conforme necessário.
- O projeto desativa a verificação de TLS (`InsecureSkipVerify: true`) para contornar sites com HTTPS mal configurado. **Use com cautela.**
- Os scrapers dependem da estrutura HTML dos sites dos mercados e podem quebrar se esses sites mudarem.

## 🧰 Tecnologias

- [Go](https://go.dev/)
- [goquery](https://github.com/PuerkitoBio/goquery) para parsing de HTML
- [telegram-bot-api](https://github.com/go-telegram-bot-api/telegram-bot-api) para a API do Telegram
- [pgx](https://github.com/jackc/pgx) como driver do PostgreSQL
- [sqlc](https://sqlc.dev/) para gerar código a partir de SQL
- [poppler-utils](https://poppler.freedesktop.org/) (`pdftoppm`) para converter PDF em imagem

## 📄 Licença

Distribuído sob a licença **GPL-3.0**. Veja o arquivo [LICENSE.md](LICENSE.md) para mais detalhes.