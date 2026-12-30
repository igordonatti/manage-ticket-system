# Sistema de gestão de ingressos

Aplicação de estudo de arquitetura baseada em espaços. O frontend React usa uma API Go, e o Redis mantém o catálogo, o inventário e as reservas temporárias. A interface e todos os endpoints do [contrato HTTP](contracts/openapi.yaml) funcionam em conjunto.

## Executar

Requer Docker com Compose. A partir da raiz do repositório:

```bash
docker compose up --build -d
docker compose ps
```

Abra http://localhost:3100. A interface chama a API pelo proxy `/api` do Nginx. A API também fica disponível em http://localhost:8080. Os dados do Redis e do PostgreSQL ficam em volumes Docker.

Para desenvolver sem Docker, use Go 1.27, Redis e `go run ./cmd/api` dentro de `backend/`. Configure `REDIS_ADDR` se o Redis não estiver em `localhost:6379`. O frontend pode ser iniciado com `npm --prefix frontend ci && npm --prefix frontend run dev`; use `VITE_API_MODE=http` e `VITE_API_BASE_URL=/api` nesse caso; o Vite encaminha `/api` à API local.

## Funcionalidades

- Cadastro e listagem de eventos, com status calculado pelo período de vendas e pelo estoque.
- Consulta de disponibilidade e versão do inventário.
- Reserva de 1 a 10 ingressos por dez minutos, com `Idempotency-Key` e baixa atômica no Redis.
- Consulta e cancelamento de reservas. Cancelar ou expirar devolve estoque uma única vez.
- Worker na API que procura reservas vencidas a cada segundo. O índice de expiração fica no Redis, permitindo retomar o trabalho após reiniciar a API.
- `/health` verifica a disponibilidade do Redis e responde 503 quando ele falha.

A API usa um único Redis, conforme o Compose. As chaves de inventário, reserva e expiração têm afinidade por evento, mas os índices globais de eventos e localização de reservas ainda impedem executar esta versão diretamente em Redis Cluster. O PostgreSQL possui apenas o esquema inicial para projeções e pedidos; não participa do fluxo de reservas. Pagamentos, confirmação de pedidos e emissão de ingressos não fazem parte do contrato HTTP atual.

## Verificar

```bash
cd backend
go fmt ./...
go test -race ./...
go vet ./...
REDIS_INTEGRATION=1 REDIS_ADDR=127.0.0.1:6379 go test -race ./internal/redisstore -count=1
cd ..
npm --prefix frontend run build
```

O teste de integração usa Redis real e limpa as chaves que cria. O teste de carga está em [tests/load/reservas.js](tests/load/reservas.js) e exige um evento já criado, com `EVENT_ID` definido.

## Material de estudo

- [Plano de estudos](docs/plano-de-estudos.md)
- [Aula 0 — primeiro servidor Go](.aulas/AULA-00.md)
- [Aula 1 — domínio de eventos](.aulas/AULA-01.md)
- [Aula 2 — Redis como estado operacional](.aulas/AULA-02.md)
- [Aula 3 — reservas e idempotência](.aulas/AULA-03.md)
- [Contrato OpenAPI](contracts/openapi.yaml)
- [Schema de persistência](database/init/001_schema.sql)

As anotações pessoais permanecem em [anotacoes-igor.md](anotacoes-igor.md).
