package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"log"
	"net/http"
	"net/url"
	"octavio/mercado-telegram/db"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/PuerkitoBio/goquery"
	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"github.com/jackc/pgx/v5"
)

func main() {
	log.Println("Starting bot")
	if err := os.MkdirAll("tmp", 0755); err != nil {
		log.Fatalf("Erro ao criar diretório tmp: %v", err)
	}

	ctx := context.Background()

	conn, err := connectWithRetry(ctx, os.Getenv("DATABASE_URL"), 10)
	if err != nil {
		log.Fatalf("❌ Não foi possível conectar ao banco: %v", err)
	}
	defer conn.Close(ctx)

	queries := db.New(conn)

	bot, err := tgbotapi.NewBotAPI(os.Getenv("TELEGRAM_BOT_TOKEN"))
	if err != nil {
		log.Panic(err)
	}

	tr := &http.Transport{
		TLSClientConfig: &tls.Config{InsecureSkipVerify: true},
	}
	client := &http.Client{Transport: tr}

	scrapers := []struct {
		name string
		fn   func(*http.Client, *db.Queries) error
	}{
		{"Roldão Atacadista", scrapRoldao},
		{"Supermercados Pague Menos", scrapPagueMenos},
		{"Delta Atacadista", scrapDelta},
		{"Supermercados São Vicente", scrapSaoVicente},
		{"Tenda Atacadista", scrapTenda},
	}

	for _, sc := range scrapers {
		runScraper(sc.name, func() error { return sc.fn(client, queries) })
		log.Printf("Enviando ofertas do %s", sc.name)
		if err := sendMessages(bot); err != nil {
			log.Printf("❌ Erro ao enviar ofertas do %s: %v", sc.name, err)
		}
	}

	if err := queries.DeleteOld(context.Background()); err != nil {
		log.Printf("Erro ao remover tabloides antigos: %v", err)
	}

	log.Println("Enviando relatório semanal")
	if err := reports(bot, queries); err != nil {
		log.Printf("Erro ao enviar relatório semanal: %v", err)
	}
}

// runScraper executa um scraper de forma isolada: qualquer erro retornado ou
// pânico inesperado é registrado no terminal e a execução segue para o próximo
// scraper, sem derrubar o programa.
func runScraper(name string, fn func() error) {
	defer func() {
		if r := recover(); r != nil {
			log.Printf("❌ Pânico ao extrair ofertas do %s: %v", name, r)
		}
	}()
	log.Printf("Extraindo ofertas do %s", name)
	if err := fn(); err != nil {
		log.Printf("❌ Erro ao extrair ofertas do %s: %v", name, err)
	}
}

func connectWithRetry(ctx context.Context, dbURL string, maxRetries int) (*pgx.Conn, error) {
	var conn *pgx.Conn
	var err error

	for i := 0; i < maxRetries; i++ {
		conn, err = pgx.Connect(ctx, dbURL)
		if err == nil {
			log.Println("✅ Conectado ao banco com sucesso!")
			return conn, nil
		}

		wait := time.Duration(15<<i) * time.Second // Ex: 15s, 30s, 60s... (limitado a 5min)
		if wait > 5*time.Minute {
			wait = 5 * time.Minute
		}
		log.Printf("⏳ Tentativa %d: falha ao conectar ao banco. Esperando %s antes de tentar novamente...\n", i+1, wait)
		time.Sleep(wait)
	}

	return nil, fmt.Errorf("❌ Falha ao conectar ao banco após %d tentativas: %w", maxRetries, err)
}

func reports(bot *tgbotapi.BotAPI, queries *db.Queries) error {
	tabloides, err := queries.GetLastWeek(context.Background())
	if err != nil {
		return err
	}

	counter := map[string]int{
		"Roldão Atacadista":         0,
		"Supermercados Pague Menos": 0,
		"Delta Supermercados":       0,
		"Supermercados São Vicente": 0,
		"Tenda Atacadista":          0,
	}

	for _, tabloide := range tabloides {
		counter[tabloide.Mercado]++
	}

	toSend := ""

	for mercado, count := range counter {
		status := "❌"
		if count > 0 {
			status = "✅"
		}
		toSend += fmt.Sprintf("%s: %s\n", mercado, status)
	}

	adminChatID, err := strconv.ParseInt(os.Getenv("ADMIN_CHAT_ID"), 10, 64)
	if err != nil {
		return fmt.Errorf("ADMIN_CHAT_ID deve ser um inteiro: %w", err)
	}

	if _, err := bot.Send(tgbotapi.NewMessage(adminChatID, "Relatório de ofertas da semana:\n\n"+toSend)); err != nil {
		return fmt.Errorf("erro ao enviar relatório: %w", err)
	}
	return nil
}

func pdfToImages(mercado string) error {
	toCreate := filepath.Join("tmp", mercado, fmt.Sprintf("%d", time.Now().Unix()))
	if err := os.MkdirAll(toCreate, 0755); err != nil {
		return err
	}
	cmd := exec.Command("pdftoppm", "-r", "80", filepath.Join("tmp", mercado, "ofertas.pdf"), filepath.Join(toCreate, "page"), "-png")
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	return cmd.Run()
}

func isImage(name string) bool {
	return strings.HasSuffix(name, ".png") || strings.HasSuffix(name, ".jpg") || strings.HasSuffix(name, ".jpeg")
}

// encodeURL normaliza URLs que podem conter espaços ou outros caracteres não
// codificados (ex.: nomes de pasta com espaços/parênteses) para um formato
// aceito pelo http.Client.
func encodeURL(raw string) string {
	if u, err := url.Parse(raw); err == nil {
		return u.String()
	}
	return raw
}

func sendMessages(bot *tgbotapi.BotAPI) error {
	channelID, err := strconv.ParseInt(os.Getenv("CHANNEL_ID"), 10, 64)
	if err != nil {
		return fmt.Errorf("CHANNEL_ID deve ser um inteiro: %w", err)
	}
	files, err := os.ReadDir("tmp")
	if err != nil {
		return err
	}

	var sendPool []tgbotapi.Chattable

	for _, file := range files {
		if !file.IsDir() {
			continue
		}
		timestamps, _ := os.ReadDir(filepath.Join("tmp", file.Name()))
		sort.Slice(timestamps, func(i, j int) bool {
			first, _ := strconv.Atoi(timestamps[i].Name())
			last, _ := strconv.Atoi(timestamps[j].Name())
			return first < last
		})

		var groups []tgbotapi.Chattable
		for _, timestamp := range timestamps {
			if !timestamp.IsDir() {
				continue
			}
			imgs, _ := os.ReadDir(filepath.Join("tmp", file.Name(), timestamp.Name()))

			var photos []any
			for _, img := range imgs {
				if !img.IsDir() && isImage(img.Name()) {
					photos = append(photos, tgbotapi.NewInputMediaPhoto(tgbotapi.FilePath(filepath.Join("tmp", file.Name(), timestamp.Name(), img.Name()))))
				}
			}

			// O Telegram aceita no máximo 10 mídias por grupo.
			for i := 0; i < len(photos); i += 10 {
				end := min(i+10, len(photos))
				groups = append(groups, tgbotapi.NewMediaGroup(channelID, photos[i:end]))
			}
		}

		// Só anuncia o mercado se houver realmente imagens para enviar.
		if len(groups) > 0 {
			sendPool = append(sendPool, tgbotapi.NewMessage(channelID, fmt.Sprintf("Ofertas do %s", file.Name())))
			sendPool = append(sendPool, groups...)
		}
	}

	for _, msg := range sendPool {
		// Grupos de mídia retornam um array de mensagens, então precisam de
		// SendMediaGroup; bot.Send espera uma única Message e falharia ao
		// desserializar a resposta.
		switch m := msg.(type) {
		case tgbotapi.MediaGroupConfig:
			if _, err := bot.SendMediaGroup(m); err != nil {
				log.Printf("Erro ao enviar grupo de mídia: %v", err)
			}
		default:
			if _, err := bot.Send(msg); err != nil {
				log.Printf("Erro ao enviar mensagem: %v", err)
			}
		}
	}

	os.RemoveAll("tmp")
	os.MkdirAll("tmp", 0755)
	return nil
}

func scrapRoldao(client *http.Client, queries *db.Queries) error {
	resp, err := client.Get("https://roldao.com.br/ofertas-do-roldao")
	if err != nil {
		return fmt.Errorf("erro na requisição: %w", err)
	}
	defer resp.Body.Close()
	doc, err := goquery.NewDocumentFromReader(resp.Body)
	if err != nil {
		return fmt.Errorf("erro ao ler HTML: %w", err)
	}

	doc.Find(".post-item.isotope-item.clearfix.post.type-post.status-publish.format-standard.has-post-thumbnail.hentry.category-ofertas.tag-diar.tag-ofertas.tag-pagar-barato.tag-pepsico.tag-preco-baixo.tag-quero-ofertas.tag-roldao.tag-seu-negocio.tag-sua-casa").Each(func(i int, s *goquery.Selection) {
		selector, exists := s.Find("a").Attr("href")
		if !exists {
			return
		}
		resp, err := client.Get(selector)
		if err != nil {
			log.Printf("Roldão: erro na requisição de %s: %v", selector, err)
			return
		}
		defer resp.Body.Close()
		doc, err := goquery.NewDocumentFromReader(resp.Body)
		if err != nil {
			log.Printf("Roldão: erro ao ler HTML: %v", err)
			return
		}

		link, err := doc.Find("#real3d_flipbook_embed-js-extra").First().Html()
		if err != nil {
			log.Printf("Roldão: erro ao extrair embed: %v", err)
			return
		}

		link = html.UnescapeString(link)
		link, err = url.QueryUnescape(link)
		if err != nil {
			log.Printf("Roldão: erro ao decodificar URL: %v", err)
			return
		}
		link = strings.Replace(link, "/* <![CDATA[ */", "", 1)
		link = strings.Replace(link, "/* ]]> */", "", 1)

		parts := strings.Split(link, " = \"")
		if len(parts) < 2 {
			log.Printf("Roldão: formato inesperado do embed, pulando")
			return
		}
		link = strings.TrimSpace(parts[1])
		if len(link) < 2 {
			log.Printf("Roldão: conteúdo do embed muito curto, pulando")
			return
		}
		link = link[:len(link)-2]
		link = strings.ReplaceAll(link, "\\", "")

		var data map[string]interface{}
		if err := json.Unmarshal([]byte(link), &data); err != nil {
			log.Printf("Roldão: erro ao decodificar JSON: %v", err)
			return
		}

		// Algumas ofertas trazem um PDF único (pdfUrl); outras já vêm com as
		// páginas como imagens pré-renderizadas no array "pages" (sem pdfUrl).
		if pdfURL, ok := data["pdfUrl"].(string); ok && pdfURL != "" {
			existsDb, err := downloadFile("ofertas.pdf", pdfURL, client, queries, "Roldão Atacadista")
			if err != nil {
				log.Printf("Roldão: erro ao baixar arquivo: %v", err)
				return
			}
			if !existsDb {
				if err := pdfToImages("Roldão Atacadista"); err != nil {
					log.Printf("Roldão: erro ao converter PDF: %v", err)
				}
			}
			return
		}

		pages, ok := data["pages"].([]interface{})
		if !ok || len(pages) == 0 {
			log.Printf("Roldão: oferta sem pdfUrl e sem páginas, pulando")
			return
		}
		timestamp := time.Now().Unix()
		for idx, p := range pages {
			pageObj, ok := p.(map[string]interface{})
			if !ok {
				continue
			}
			src, ok := pageObj["src"].(string)
			if !ok || src == "" {
				continue
			}
			if _, err := downloadFile(filepath.Join(strconv.Itoa(int(timestamp)), fmt.Sprintf("%d.jpg", idx)), encodeURL(src), client, queries, "Roldão Atacadista"); err != nil {
				log.Printf("Roldão: erro ao baixar página %d: %v", idx, err)
			}
		}
	})
	return nil
}

func scrapPagueMenos(client *http.Client, queries *db.Queries) error {
	resp, err := client.Get("https://www.superpaguemenos.com.br/jornal-de-ofertas")
	if err != nil {
		return fmt.Errorf("erro na requisição: %w", err)
	}
	defer resp.Body.Close()

	doc, err := goquery.NewDocumentFromReader(resp.Body)
	if err != nil {
		return fmt.Errorf("erro ao ler HTML: %w", err)
	}

	var links []*goquery.Selection

	doc.Find(".showcase-shelf-banner .text-center a").Each(func(i int, s *goquery.Selection) {
		links = append(links, s)
	})
	doc.Find(".owl-stage .item a").Each(func(i int, s *goquery.Selection) {
		links = append(links, s)
	})

	for _, s := range links {
		href, exists := s.Attr("href")
		if !exists {
			continue
		}

		if !strings.Contains(href, "superpaguemenos.com.br") && !strings.Contains(href, "//io.convertiez.com.br") {
			href = "https://www.superpaguemenos.com.br" + href
		} else if strings.Contains(href, "io.convertiez.com.br") {
			parts := strings.Split(href, "io.convertiez.com.br/")
			if len(parts) < 2 {
				log.Printf("Pague Menos: URL convertiez em formato inesperado: %s", href)
				continue
			}
			href = "https://io.convertiez.com.br/" + parts[1]
		}
		href = strings.ReplaceAll(href, "///", "//")
		existsDb, err := downloadFile("ofertas.pdf", href, client, queries, "Supermercados Pague Menos")
		if err != nil {
			log.Printf("Pague Menos: erro ao baixar arquivo: %v", err)
			continue
		}
		if !existsDb {
			if err := pdfToImages("Supermercados Pague Menos"); err != nil {
				log.Printf("Pague Menos: erro ao converter PDF: %v", err)
			}
		}
	}
	return nil
}

func scrapDelta(client *http.Client, queries *db.Queries) error {
	resp, err := client.Get("https://www.deltasuper.com.br/ofertas-salto/")
	if err != nil {
		return fmt.Errorf("erro na requisição: %w", err)
	}
	defer resp.Body.Close()
	doc, err := goquery.NewDocumentFromReader(resp.Body)
	if err != nil {
		return fmt.Errorf("erro ao ler HTML: %w", err)
	}

	doc.Find(".jet-listing-grid__item").Each(func(i int, s *goquery.Selection) {
		timestamp := time.Now().Unix()
		href, exists := s.Find("a").First().Attr("href")
		if !exists {
			return
		}
		resp, err := client.Get(href)
		if err != nil {
			log.Printf("Delta: erro na requisição de %s: %v", href, err)
			return
		}
		defer resp.Body.Close()
		doc, err := goquery.NewDocumentFromReader(resp.Body)
		if err != nil {
			log.Printf("Delta: erro ao ler HTML: %v", err)
			return
		}
		doc.Find(".gallery-item").Each(func(j int, s *goquery.Selection) {
			href, exists := s.Find("a").First().Attr("href")
			if !exists {
				return
			}
			if _, err := downloadFile(filepath.Join(strconv.Itoa(int(timestamp)), fmt.Sprintf("%d-%d.jpg", i, j)), href, client, queries, "Delta Supermercados"); err != nil {
				log.Printf("Delta: erro ao baixar imagem: %v", err)
			}
		})
	})
	return nil
}

func scrapSaoVicente(client *http.Client, queries *db.Queries) error {
	resp, err := client.Get("https://www.svicente.com.br/ofertas")
	if err != nil {
		return fmt.Errorf("erro na requisição: %w", err)
	}
	defer resp.Body.Close()
	doc, err := goquery.NewDocumentFromReader(resp.Body)
	if err != nil {
		return fmt.Errorf("erro ao ler HTML: %w", err)
	}

	doc.Find("#Salto div.experience-saoVicente_layouts-gridItem div.viewFlyer_component div.img_desktop").Each(func(i int, s *goquery.Selection) {
		href, exists := s.Find("a[target=_blank]").First().Attr("href")
		if !exists {
			return
		}
		existsDb, err := downloadFile("ofertas.pdf", "https://www.svicente.com.br"+href, client, queries, "Supermercados São Vicente")
		if err != nil {
			log.Printf("São Vicente: erro ao baixar arquivo: %v", err)
			return
		}
		if !existsDb {
			if err := pdfToImages("Supermercados São Vicente"); err != nil {
				log.Printf("São Vicente: erro ao converter PDF: %v", err)
			}
		}
	})
	return nil
}

func scrapTenda(client *http.Client, queries *db.Queries) error {
	resp, err := client.Get("https://api.tendaatacado.com.br/api/public/branch/flyers?per_page=12")
	if err != nil {
		return fmt.Errorf("erro na requisição: %w", err)
	}
	defer resp.Body.Close()

	responseData, err := io.ReadAll(resp.Body)
	if err != nil {
		return fmt.Errorf("erro ao ler resposta: %w", err)
	}

	var data map[string]interface{}
	if err := json.Unmarshal(responseData, &data); err != nil {
		return fmt.Errorf("erro ao decodificar JSON: %w", err)
	}

	items, ok := data["data"].([]interface{})
	if !ok {
		return fmt.Errorf("campo 'data' ausente ou em formato inesperado")
	}

	for i, item := range items {
		object, ok := item.(map[string]interface{})
		if !ok {
			continue
		}
		timestamp := time.Now().Unix()
		branch, ok := object["branch"].(map[string]interface{})
		if !ok {
			continue
		}
		name, ok := branch["name"].(string)
		if !ok || name != "Salto" {
			continue
		}
		pages, ok := object["pages"].([]interface{})
		if !ok {
			continue
		}
		for j, page := range pages {
			pageObj, ok := page.(map[string]interface{})
			if !ok {
				continue
			}
			imageURL, ok := pageObj["image"].(string)
			if !ok {
				continue
			}
			if _, err := downloadFile(filepath.Join(strconv.Itoa(int(timestamp)), fmt.Sprintf("%d-%d.jpeg", i, j)), imageURL, client, queries, "Tenda Atacadista"); err != nil {
				log.Printf("Tenda: erro ao baixar imagem: %v", err)
			}
		}
		break
	}
	return nil
}

func downloadFile(filename string, url string, client *http.Client, queries *db.Queries, mercado string) (bool, error) {
	resp, err := client.Get(url)
	if err != nil {
		return false, err
	}
	defer resp.Body.Close()

	// Lemos todo o corpo em um buffer enquanto calculamos o hash, para poder
	// verificar no banco antes de gravar qualquer arquivo em disco.
	h := sha256.New()
	var buf bytes.Buffer
	if _, err := io.Copy(&buf, io.TeeReader(resp.Body, h)); err != nil {
		return false, err
	}
	sha256sum := fmt.Sprintf("%x", h.Sum(nil))

	// Verifica no banco. Só tratamos como "novo" quando não há linha; qualquer
	// outro erro de banco é propagado em vez de silenciado.
	returned, err := queries.GebById(context.Background(), sha256sum)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return false, fmt.Errorf("erro ao consultar banco: %w", err)
	}
	if returned.ID != "" {
		return true, nil // já existe; não grava nada nem cria diretórios
	}

	// Só agora criamos os diretórios, evitando pastas vazias para tabloides já existentes.
	pathMercado := filepath.Join("tmp", mercado)
	if err := os.MkdirAll(pathMercado, 0755); err != nil {
		return false, err
	}
	if dir := filepath.Dir(filename); dir != "." {
		if err := os.MkdirAll(filepath.Join(pathMercado, dir), 0755); err != nil {
			return false, err
		}
	}

	if err := os.WriteFile(filepath.Join(pathMercado, filename), buf.Bytes(), 0644); err != nil {
		return false, err
	}

	if _, err := queries.CreateTabloide(context.Background(), db.CreateTabloideParams{
		ID:      sha256sum,
		Mercado: mercado,
	}); err != nil {
		return false, fmt.Errorf("erro ao salvar no banco: %w", err)
	}
	return false, nil
}
