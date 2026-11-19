package main

import (
	"context"
	"crypto/tls"
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"time"

	"tecnomail/internal/expresso"
	"tecnomail/internal/openrouter"
	"tecnomail/internal/vault"
	"tecnomail/internal/web"
	"tecnomail/internal/worker"
)

func main() {
	if err := run(os.Args[1:]); err != nil {
		log.Fatal(err)
	}
}

func run(args []string) error {
	return runWithListener(args, net.Listen)
}

func runWithListener(args []string, listenTCP func(string, string) (net.Listener, error)) error {
	configDir, err := os.UserConfigDir()
	if err != nil {
		return errors.New("não foi possível localizar a pasta de configuração")
	}
	defaultDir := filepath.Join(configDir, "Tecnomail")
	if len(args) > 0 && args[0] == "reset" {
		flags := flag.NewFlagSet("reset", flag.ContinueOnError)
		dir := flags.String("data-dir", defaultDir, "pasta de dados locais")
		confirm := flags.Bool("confirmar", false, "autorizar a exclusão de todos os dados locais")
		if err := flags.Parse(args[1:]); err != nil {
			return err
		}
		if !*confirm || flags.NArg() != 0 {
			return errors.New("pare o Tecnomail e use reset -confirmar para excluir todos os dados locais")
		}
		if err := vault.Reset(*dir); err != nil {
			return err
		}
		fmt.Println("Dados locais excluídos. Inicie o Tecnomail para criar um novo cofre.")
		return nil
	}

	flags := flag.NewFlagSet("tecnomail", flag.ContinueOnError)
	listen := flags.String("listen", "127.0.0.1:8090", "endereço de escuta do painel")
	origin := flags.String("origin", "", "URL HTTPS exata usada pelos navegadores na rede")
	cert := flags.String("tls-cert", "", "certificado HTTPS em PEM")
	key := flags.String("tls-key", "", "chave do certificado HTTPS em PEM")
	dir := flags.String("data-dir", defaultDir, "pasta de dados locais")
	demo := flags.Bool("demo", false, "abrir uma caixa sintética isolada no loopback")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if flags.NArg() != 0 {
		return errors.New("argumentos inesperados. Use -h")
	}
	public, err := panelURL(*listen, *origin, *cert, *key, *demo)
	if err != nil {
		return err
	}
	var store *vault.Store
	var scanner worker.Scanner
	var mailWriter *expresso.Writer
	var classifier worker.Classifier
	if *demo {
		store, err = vault.Demo(demoState(time.Now()))
	} else {
		store, err = vault.Open(*dir)
		source := expresso.New()
		scanner = source
		mailWriter = expresso.NewWriter(store, source)
		classifier = openrouter.New()
	}
	if err != nil {
		return err
	}
	defer store.Close()

	process := worker.New(store, scanner, classifier)
	if mailWriter != nil {
		process.SetInboxOrganizer(mailWriter)
	}
	ui, err := web.New(store, process, mailWriter, public.Host, public.Scheme == "https", *demo)
	if err != nil {
		return err
	}
	if !*demo && *listen == "127.0.0.1:8090" && public.Scheme == "http" {
		ui.EnableLocalNetwork()
		defer ui.CloseLocalNetwork()
	}
	listener, err := listenTCP("tcp", *listen)
	if err != nil {
		return err
	}
	defer listener.Close()
	service := &http.Server{Handler: ui.Handler(), ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout: 15 * time.Second, WriteTimeout: 30 * time.Second, IdleTimeout: 45 * time.Second,
		MaxHeaderBytes: 32 << 10, TLSConfig: &tls.Config{MinVersion: tls.VersionTLS12}}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	done := make(chan struct{})
	go func() {
		defer close(done)
		process.Run(ctx)
	}()
	httpDone := make(chan struct{})
	go func() {
		defer close(httpDone)
		<-ctx.Done()
		shutdown, cancel := context.WithTimeout(context.Background(), 8*time.Second)
		defer cancel()
		if err := service.Shutdown(shutdown); err != nil {
			service.Close()
		}
	}()
	fmt.Printf("Tecnomail · %s\n", public.String())
	if code := ui.SetupCode(); code != "" {
		fmt.Printf("Código inicial do cofre: %s\n", code)
	}
	if len(args) == 0 {
		openBrowser(public.String())
	}
	if public.Scheme == "https" {
		err = service.ServeTLS(listener, *cert, *key)
	} else {
		err = service.Serve(listener)
	}
	stop()
	<-done
	<-httpDone
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

func panelURL(listen, origin, cert, key string, demo bool) (*url.URL, error) {
	host, port, err := net.SplitHostPort(listen)
	if err != nil || port == "" || port == "0" {
		return nil, errors.New("informe um endereço de escuta com porta fixa")
	}
	ip := net.ParseIP(host)
	loopback := ip != nil && ip.IsLoopback()
	if demo && !loopback {
		return nil, errors.New("a demonstração requer endereço de loopback")
	}
	if (cert == "") != (key == "") {
		return nil, errors.New("informe o certificado e a chave HTTPS juntos")
	}
	if cert == "" {
		if !loopback || origin != "" {
			return nil, errors.New("acesso pela rede local requer -tls-cert, -tls-key e -origin")
		}
		return &url.URL{Scheme: "http", Host: listen}, nil
	}
	if origin == "" && loopback {
		origin = "https://" + listen
	}
	address, err := url.Parse(origin)
	if err != nil || address.Scheme != "https" || address.Hostname() == "" || address.User != nil ||
		(address.Path != "" && address.Path != "/") || address.ForceQuery || address.RawQuery != "" ||
		address.Fragment != "" || strings.ContainsAny(address.Host, "* ") {
		return nil, errors.New("informe em -origin a URL HTTPS exata do painel")
	}
	address.Path = ""
	return address, nil
}
