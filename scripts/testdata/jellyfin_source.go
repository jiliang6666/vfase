package main

import (
	"fmt"
	"log"
	"net"
	"net/http"
)

func main() {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		log.Fatal(err)
	}
	fmt.Printf("http://%s/jellyfin\n", listener.Addr())
	const sourceUser = "eac415f8be92477ebb30782be799ff72"
	log.Fatal(http.Serve(listener, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.Header.Get("X-Emby-Token") != "fixture-jellyfin-key" || r.URL.Query().Has("api_key") {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/jellyfin/System/Info":
			fmt.Fprint(w, `{"Id":"fixture-jellyfin"}`)
		case "/jellyfin/Users":
			fmt.Fprintf(w, `[{"Id":"%s","Name":"Jellyfin 测试用户","LastLoginDate":"2025-01-02T03:04:05Z"}]`, sourceUser)
		case "/jellyfin/Items":
			if query := r.URL.Query(); query.Get("UserId") != sourceUser || query.Get("EnableUserData") != "true" {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			fmt.Fprint(w, `{"Items":[{"Id":"fixture-item","Name":"ABC-123 API 测试","Path":"/old-media/ABC-123.mkv","Type":"Movie","UserData":{"Played":true,"PlayCount":4,"PlaybackPositionTicks":234500000,"IsFavorite":true,"LastPlayedDate":"2025-01-02T03:04:05Z"}}],"TotalRecordCount":1}`)
		case "/jellyfin/Persons":
			query := r.URL.Query()
			if query.Get("IsFavorite") == "true" {
				if query.Get("UserId") != sourceUser || query.Get("EnableUserData") != "true" {
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				fmt.Fprint(w, `{"Items":[{"Id":"fixture-person","Name":"API Actor","UserData":{"IsFavorite":true}}],"TotalRecordCount":1}`)
				return
			}
			if query.Get("EnableImages") != "true" {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			fmt.Fprint(w, `{"Items":[{"Id":"fixture-person","Name":"API Actor","OriginalTitle":"Fixture Original","Overview":"Fixture Bio","PremiereDate":"1998-03-31T00:00:00Z","Tags":["JellyfinTag"],"ImageTags":{"Primary":"fixture-tag"}}],"TotalRecordCount":1}`)
		case "/jellyfin/Items/fixture-person/Images/Primary":
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write([]byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n', 0, 0, 0, 0})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})))
}
