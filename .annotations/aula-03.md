to achando muito interessante esse context que estamos utilizando na api, ele vai levando as infos da aplicacao que a gente consiga utilizar.
    
## Respostas checkpoint:

 ### 1. Os diferentes timeouts

  Você não sabia. A distinção é:

  - timeout do servidor HTTP: limita etapas da comunicação entre cliente e API;
  - timeout do Redis: limita conexão, leitura e escrita entre API e Redis;
  - deadline do contexto: limita uma operação completa e propaga seu cancelamento pelas camadas.

  Exemplo:

  requisição HTTP
      └── r.Context()
             └── timeout do health: 500 ms
                      └── Ping no Redis

  ### 2. Por que Event não conhece JSON ou Redis?

  Sua resposta está correta.

  Event protege regras de negócio. Onde o evento é armazenado ou como é apresentado são responsabilidades externas:

  Event          → regras
  httpapi        → JSON e HTTP
  redisstore     → Redis

  ### 3. Por que o main cria a implementação?

  Correto.

  O main é o ponto de composição:

  redisClient := redisstore.New(redisAddr)
  repository := redisstore.NewEventRepository(redisClient)
  handler := httpapi.NewHandler(repository)

  As camadas dependem de contratos; o main escolhe e conecta os objetos concretos.

  ### 4. Cliente Redis por requisição

  Sua resposta sobre sharding não está relacionada a essa pergunta.

  Criar um cliente por requisição criaria também estruturas e pools de conexão repetidamente:

  requisição 1 → cliente e pool novos
  requisição 2 → cliente e pool novos
  requisição 3 → cliente e pool novos

  Isso desperdiçaria conexões, memória e tempo. Sharding é a divisão dos dados entre nós e independe do número de objetos
  redis.Client criados pela aplicação.

  Usamos:

  um redis.Client compartilhado
          ↓
  um pool reutilizado por várias requisições

  ### 5. Conversão depois de HGETALL

  Sua resposta está essencialmente correta.

  Redis armazena os valores do hash como bytes/texto. go-redis devolve:

  map[string]string

  Por isso precisamos converter:

  "100"  → int
  "5000" → int64
  "2026-10-10T20:00:00Z" → time.Time
  "draft" → event.Status

  ### 6. Identidade, chave e campo

  Aqui houve uma confusão: a identidade não é o shard.

  event-001

  É a identidade de domínio do evento.

  event:{event-001}

  É o endereço completo usado para encontrar o hash no Redis.

  Dentro desse hash:

  id → event-001

  é um campo armazenado para conseguirmos reconstruir a entidade.

  O trecho:

  {event-001}

  é a hash tag. O Redis calcula um slot a partir dela, e esse slot pertence a algum shard:

  event-001
      ↓ hash
  slot 1500
      ↓
  Shard A

  O evento não “é” o shard; sua identidade ajuda o Redis a decidir em qual shard suas chaves ficarão.

  ### 7. Evento separado do inventário

  Sua resposta está correta.

  O evento contém metadados relativamente estáveis:

  nome
  local
  data
  preço
  capacidade original

  O inventário contém estado operacional alterado frequentemente:

  available
  reserved
  sold

  Separá-los permite alterar disponibilidade sem reescrever todos os dados do evento.

  ### 8. go test -race e go vet

  Sua direção está correta, com uma limitação importante.

  go test -race executa os testes observando acessos concorrentes inseguros à memória. Porém, ele não detecta automaticamente
  todos os erros lógicos de concorrência no Redis.

  Por exemplo, duas requisições podem vender ingressos demais sem produzir uma data race na memória Go.

  go vet faz análise estática procurando construções suspeitas, como:

  log.Println("erro: %v", err)

  Ele não executa testes nem comprova consistência da aplicação.

  ## Resultado da revisão

  - Corretas: 2, 3 e 7.
  - Corretas com complemento: 5 e 8.
  - Precisavam de correção: 1, 4 e 6.
