package stock

import (
	"crypto/sha256"
	"encoding/hex"
	"slices"
	"strings"

	"github.com/umpty/layerdust/internal/engine"
)

// emptyLayer is the hash of an archive without files, which steps like WORKDIR leave.
const emptyLayer = "sha256:5f70bf18a086007016e948b04aed3b82103a36bea41755b6cddfaf10ace3c6ef"

// blockSize is what a layer without files takes in the store of containerd.
const blockSize = 4096

// chain names each layer together with everything below it, the way docker does.
func chain(layers []string) []string {
	names := make([]string, len(layers))

	for index, layer := range layers {
		if index == 0 {
			names[index] = layer

			continue
		}

		sum := sha256.Sum256([]byte(names[index-1] + " " + layer))
		names[index] = "sha256:" + hex.EncodeToString(sum[:])
	}

	return names
}

type choice int

const (
	never choice = iota
	maybe
	always
)

// madeBy finds the step that made each layer. The history also lists steps that made no layer,
// without marking them, so these are told from their instruction. It returns nothing when the two do not fit.
func madeBy(layers []string, history []engine.Step) []engine.Step {
	steps := slices.Clone(history)
	slices.Reverse(steps)

	for _, trust := range []bool{true, false} {
		if made := match(layers, steps, trust); made != nil {
			return made
		}
	}

	return nil
}

func match(layers []string, steps []engine.Step, trust bool) []engine.Step {
	how := make([]choice, len(steps))
	for index := range steps {
		how[index] = choose(&steps[index], trust)
	}

	fits := fitting(layers, steps, how)
	if !fits[0][0] {
		return nil
	}

	made := make([]engine.Step, 0, len(layers))

	for step := range steps {
		layer := len(made)
		if how[step] != never && layer < len(layers) && suits(steps[step], layers[layer]) && fits[step+1][layer+1] {
			made = append(made, steps[step])
		}
	}

	return made
}

func choose(step *engine.Step, trust bool) choice {
	switch {
	case step.Size > 0:
		return always
	case trust && onlySettings(step.CreatedBy):
		return never
	default:
		return maybe
	}
}

// fitting tells for each step and layer whether the steps from there on can have made the layers from there on.
func fitting(layers []string, steps []engine.Step, how []choice) [][]bool {
	fits := make([][]bool, len(steps)+1)
	for step := range fits {
		fits[step] = make([]bool, len(layers)+1)
	}

	fits[len(steps)][len(layers)] = true

	for step := range slices.Backward(steps) {
		for layer := range fits[step] {
			taken := layer < len(layers) && suits(steps[step], layers[layer]) && fits[step+1][layer+1]

			switch how[step] {
			case never:
				fits[step][layer] = fits[step+1][layer]
			case maybe:
				fits[step][layer] = taken || fits[step+1][layer]
			case always:
				fits[step][layer] = taken
			}
		}
	}

	return fits
}

func suits(step engine.Step, layer string) bool {
	return layer != emptyLayer || step.Size <= blockSize
}

// onlySettings tells whether an instruction changes how a container starts and never its files.
func onlySettings(instruction string) bool {
	instruction = strings.TrimPrefix(instruction, "/bin/sh -c #(nop)")

	word, _, _ := strings.Cut(strings.TrimSpace(instruction), " ")

	switch word {
	case "CMD", "ENTRYPOINT", "ENV", "EXPOSE", "LABEL", "USER", "VOLUME", "STOPSIGNAL", "HEALTHCHECK", "ARG", "SHELL",
		"MAINTAINER", "ONBUILD":
		return true
	default:
		return false
	}
}
