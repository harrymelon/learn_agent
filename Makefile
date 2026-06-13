eval:
	GOCACHE=/private/tmp/learn_agent_go_cache go run . eval

show:
	GOCACHE=/private/tmp/learn_agent_go_cache go run . runtime-show $(ID)

test:
	GOCACHE=/private/tmp/learn_agent_go_cache go test ./...
