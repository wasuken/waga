package main

import (
	"embed"
	"html/template"
	"net/http"
	"strings"
	"time"
)

//go:embed layout.html
var layoutHTML string

//go:embed static/*
var siteAssets embed.FS

var siteJST = time.FixedZone("JST", 9*60*60)

func renderPage(w http.ResponseWriter, r *http.Request, tmpl *template.Template, title string, content any) {
	section := r.URL.Path
	switch {
	case strings.HasPrefix(section, "/articles/"):
		section = "/"
	case strings.HasPrefix(section, "/runs/"):
		section = "/runs"
	}
	data := struct {
		Title, Section, Date string
		Content              any
	}{title, section, time.Now().In(siteJST).Format(time.DateOnly), content}

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_ = tmpl.Execute(w, data)
}
