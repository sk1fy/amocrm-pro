package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
)

func TestCatalogRequiresExplicitPublicWidget(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Requested-With") != "XMLHttpRequest" || r.Header.Get("Authorization") != "Bearer fixture" {
			http.Error(w, "missing auth", http.StatusUnauthorized)
			return
		}
		if r.URL.Path != "/ajax/settings/widgets/category/telephony/1" {
			fmt.Fprint(w, `{"count":0,"integrations":[]}`)
			return
		}
		if r.URL.Query().Get("offset") == "0" {
			fmt.Fprint(w, `{"count":251,"integrations":{
				"1":{"code":"public","name":"Public","is_private":false,"type":"widget"},
				"2":{"code":"private","name":"Private","is_private":true,"type":"widget"},
				"3":{"code":"unclassified","name":"Unclassified","type":"widget"},
				"4":{"code":"external","name":"External","is_private":false,"type":"integration"},
				"5":{"id":5,"code":"conflict","name":"Conflict","is_private":false,"type":"widget"}
			}}`)
			return
		}
		if r.URL.Query().Get("offset") != "250" {
			http.Error(w, "bad offset", http.StatusBadRequest)
			return
		}
		fmt.Fprint(w, `{"count":251,"integrations":[
			{"code":"public-second","name":"Other","is_private":false,"type":"widget"},
			{"id":7,"code":"conflict","name":"Conflict","is_private":true,"type":"widget"}
		]}`)
	}))
	defer server.Close()
	items, err := readCatalog(t.Context(), server.Client(), "fixture", server.URL)
	if err != nil {
		t.Fatal(err)
	}
	codes := make([]string, 0, len(items))
	for _, item := range items {
		codes = append(codes, item.Code)
	}
	if !slices.Equal(codes, []string{"public", "public-second"}) {
		t.Fatalf("unexpected public codes: %v", codes)
	}
}

func TestCatalogRejectsOverlappingOffset(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/ajax/settings/widgets/category/telephony/1" {
			if r.URL.Query().Get("offset") == "0" {
				fmt.Fprint(w, `{"count":500,"integrations":[{"id":7,"code":"public","name":"Public","is_private":false,"type":"widget"}]}`)
			} else {
				fmt.Fprint(w, `{"count":500,"integrations":[{"id":7,"code":"public","name":"Public","is_private":false,"type":"widget"},
				{"id":8,"code":"another","name":"Another","is_private":false,"type":"widget"}]}`)
			}
			return
		}
		fmt.Fprint(w, `{"count":0,"integrations":[]}`)
	}))
	defer server.Close()
	if snapshot, err := readCatalog(t.Context(), server.Client(), "fixture", server.URL); err == nil || snapshot != nil {
		t.Fatalf("published non-advancing catalogue: %v, %v", snapshot, err)
	}
}
