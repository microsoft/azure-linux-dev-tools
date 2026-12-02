// Copyright (c) Microsoft Corporation.
// Licensed under the MIT License.

package component

import (
	"errors"
	"fmt"
	"regexp"
	"strings"

	"github.com/microsoft/azure-linux-dev-tools/internal/app/azldev/core/sources"
	"github.com/microsoft/azure-linux-dev-tools/internal/rpm/spec"
)

var (
	renderReleaseMacro = regexp.MustCompile(`^%(?:\{\??([A-Za-z_][A-Za-z0-9_]*)\}|([A-Za-z_][A-Za-z0-9_]*))$`)
	renderMacroLine    = regexp.MustCompile(
		`^[ \t]*%(?:global|define)[ \t]+([A-Za-z_][A-Za-z0-9_]*)(?:\([^)]*\))?[ \t]+(.*)$`)
	errNoRenderAutoreleaseAlias = errors.New("no one-level autorelease alias")
)

type renderAutoreleaseAlias struct {
	line          int
	prefix, value string
}

// findRenderAutoreleaseAlias follows only a single Release macro reference.
// It never follows another alias or rewrites an unrelated macro definition.
func findRenderAutoreleaseAlias(opened *spec.Spec, release string) (*renderAutoreleaseAlias, error) {
	macro := renderReleaseMacro.FindStringSubmatch(strings.TrimSpace(release))
	if macro == nil || sources.ReleaseUsesAutorelease(release) {
		return nil, errNoRenderAutoreleaseAlias
	}

	name := macro[1] + macro[2]
	count, usesAutorelease := 0, false

	var alias *renderAutoreleaseAlias

	inChangelog := false

	err := opened.Visit(func(ctx *spec.Context) error {
		if ctx.CurrentSection.SectName == "%changelog" {
			inChangelog = true
		}

		if inChangelog || ctx.RawLine == nil {
			return nil
		}

		line := *ctx.RawLine

		match := renderMacroLine.FindStringSubmatchIndex(line)
		if match == nil || line[match[2]:match[3]] != name {
			return nil
		}

		count++
		alias = &renderAutoreleaseAlias{
			line: ctx.CurrentLineNum, prefix: line[:match[4]], value: line[match[4]:match[5]],
		}
		usesAutorelease = usesAutorelease || sources.ReleaseUsesAutorelease(alias.value)

		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("finding Release macro %#q:\n%w", name, err)
	}

	if !usesAutorelease {
		return nil, errNoRenderAutoreleaseAlias
	}

	if count != 1 {
		return nil, fmt.Errorf("'Release' macro %#q has %d definitions; autorelease base management requires one",
			name, count)
	}

	return alias, nil
}

func renderSpecAutoreleaseValue(opened *spec.Spec, release string) (string, error) {
	alias, err := findRenderAutoreleaseAlias(opened, release)
	if errors.Is(err, errNoRenderAutoreleaseAlias) {
		return release, nil
	}

	if err != nil {
		return "", err
	}

	return alias.value, nil
}

func updateRenderAutorelease(opened *spec.Spec, tags releaseTags, update releaseUpdate) error {
	updated := make(map[int]bool)

	for pkg, release := range tags {
		if sources.ReleaseUsesAutorelease(release) {
			if err := opened.UpdateExistingTagFunc(pkg, "Release", update); err != nil {
				return fmt.Errorf("updating upstream Release for %s:\n%w", describeReleasePackage(pkg), err)
			}

			continue
		}

		alias, err := findRenderAutoreleaseAlias(opened, release)
		if errors.Is(err, errNoRenderAutoreleaseAlias) {
			continue
		}

		if err != nil {
			return err
		}

		if updated[alias.line] {
			continue
		}

		value, err := update(alias.value)
		if err != nil {
			return fmt.Errorf("updating indirect autorelease at line %d:\n%w", alias.line+1, err)
		}

		opened.ReplaceLine(alias.line, alias.prefix+value)
		updated[alias.line] = true
	}

	return nil
}

func rewriteAutoreleaseArguments(release string, update releaseUpdate) (string, error) {
	var result strings.Builder

	for index := 0; index < len(release); {
		switch {
		case strings.HasPrefix(release[index:], "%%"):
			result.WriteString("%%")

			index += 2
		case strings.HasPrefix(release[index:], "%{"):
			end, err := autoreleaseMacroEnd(release, index)
			if err != nil {
				return "", err
			}

			body, err := rewriteAutoreleaseBody(release[index+2:end], update)
			if err != nil {
				return "", err
			}

			result.WriteString("%{" + body + "}")

			index = end + 1
		case strings.HasPrefix(release[index:], "%autorelease") &&
			(index+len("%autorelease") == len(release) || autoreleaseSpace(release[index+len("%autorelease")])):
			arguments, err := update(release[index+len("%autorelease"):])
			if err != nil {
				return "", err
			}

			result.WriteString("%autorelease" + arguments)

			return result.String(), nil
		default:
			result.WriteByte(release[index])
			index++
		}
	}

	return result.String(), nil
}

func rewriteAutoreleaseBody(body string, update releaseUpdate) (string, error) {
	switch {
	case body == "?autorelease":
		arguments, err := update("")
		if err != nil {
			return "", err
		}

		if arguments != "" {
			// Conditional expansion needs an explicit invocation to pass macro arguments.
			body += ":%{autorelease" + arguments + "}"
		}

		return body, nil
	case body == "autorelease" || strings.HasPrefix(body, "autorelease ") ||
		strings.HasPrefix(body, "autorelease\t"):
		arguments, err := update(body[len("autorelease"):])

		return "autorelease" + arguments, err
	default:
		return rewriteAutoreleaseArguments(body, update)
	}
}

func autoreleaseMacroEnd(value string, start int) (int, error) {
	depth := 0

	for index := start + 1; index < len(value); index++ {
		switch value[index] {
		case '{':
			depth++
		case '}':
			depth--
			if depth == 0 {
				return index, nil
			}
		}
	}

	return 0, fmt.Errorf("unclosed macro in autorelease expression %#q", value)
}

type autoreleaseArgument struct {
	start, end int
	value      string
}

func tokenizeAutoreleaseArguments(arguments string) ([]autoreleaseArgument, error) {
	var tokens []autoreleaseArgument

	for index := 0; index < len(arguments); {
		if autoreleaseSpace(arguments[index]) {
			index++

			continue
		}

		start := index

		var quote byte

		for index < len(arguments) && (quote != 0 || !autoreleaseSpace(arguments[index])) {
			switch {
			case arguments[index] == '\\' && index+1 < len(arguments):
				index += 2
			case strings.HasPrefix(arguments[index:], "%{"):
				end, err := autoreleaseMacroEnd(arguments, index)
				if err != nil {
					return nil, err
				}

				index = end + 1
			case arguments[index] == quote:
				quote = 0
				index++
			case quote == 0 && (arguments[index] == '\'' || arguments[index] == '"'):
				quote = arguments[index]
				index++
			default:
				index++
			}
		}

		tokens = append(tokens, autoreleaseArgument{start: start, end: index, value: arguments[start:index]})
	}

	return tokens, nil
}

func autoreleaseOption(arguments, option string) (argument autoreleaseArgument, found bool, err error) {
	tokens, err := tokenizeAutoreleaseArguments(arguments)
	if err != nil {
		return autoreleaseArgument{}, false, err
	}

	for index := 0; index < len(tokens); index++ {
		token := tokens[index]
		if option == "-p" && token.value == option {
			return token, true, nil
		}

		if strings.HasPrefix(token.value, "-b") {
			token.value = strings.TrimPrefix(token.value[2:], "=")
			if token.value == "" && index+1 < len(tokens) {
				index++
				token.end, token.value = tokens[index].end, tokens[index].value
			}

			if option == "-b" {
				return token, true, nil
			}
		} else if (token.value == "-e" || token.value == "-s") && index+1 < len(tokens) {
			index++
		}
	}

	return autoreleaseArgument{}, false, nil
}

func renderAutoreleaseOption(release, option string) (value string, found bool, err error) {
	_, err = rewriteAutoreleaseArguments(release, func(arguments string) (string, error) {
		if !found {
			var argument autoreleaseArgument

			argument, found, err = autoreleaseOption(arguments, option)
			value = argument.value
		}

		return arguments, err
	})

	return value, found, err
}

func updateAutoreleaseBase(arguments, number string, remove bool) (string, error) {
	argument, found, err := autoreleaseOption(arguments, "-b")
	if err != nil {
		return "", err
	}

	if !found {
		if remove {
			return arguments, nil
		}

		return arguments + " -b " + number, nil
	}

	if remove {
		start := argument.start
		if start > 0 && autoreleaseSpace(arguments[start-1]) {
			start--
		}

		return arguments[:start] + arguments[argument.end:], nil
	}

	return arguments[:argument.start] + "-b " + number + arguments[argument.end:], nil
}

func autoreleaseSpace(character byte) bool {
	return character == ' ' || character == '\t' || character == '\r' || character == '\n'
}
