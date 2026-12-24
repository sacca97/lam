//go:build gui

package app

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func latexPage(t *testing.T, src string, files map[string]string) *mdLayout {
	t.Helper()
	read := func(name string, _ int64) ([]byte, error) {
		if s, ok := files[strings.TrimPrefix(name, "/d/")]; ok {
			return []byte(s), nil
		}
		return nil, errors.New("no such file")
	}
	return layoutLatex(parseLatex(src, newTexFiles("/d/main.tex", read)), 500, 16, fakeRuler, newTexSetter())
}

func latexText(t *testing.T, src string, files map[string]string) string {
	t.Helper()
	return strings.Join(strings.Fields(strings.Join(textsOf(latexPage(t, src, files)), " ")), " ")
}

func TestLatexText(t *testing.T) {
	for _, c := range []struct{ name, src, want string }{
		{"preamble", "\\documentclass{article}\\foo{x}[y]{z}\n\\begin{document}Hi\\end{document} after", "Hi"},
		{"quotes and dashes", "``a'' 1--2 --- b~c", "“a” 1–2 — b c"},
		{"accents", `\'e \"{o} \c{c} \v s na\"{\i}ve`, "é ö ç š naïve"},
		{"comment", "a% not this\nb\n\n% nor this\nc 5\\%", "ab c 5%"},
		{"macros", `\newcommand{\sys}{Lam}\newcommand{\two}[2][x]{#1-#2}\sys\ \two{b} \two[a]{b}`, "Lam x-b a-b"},
		{"def", `\def\hi#1{<#1>}\hi{you}`, "<you>"},
		{"argument after a name", `\newcommand{\w}[1]{\sys#1}\newcommand{\sys}{S}\w{abc}`, "Sabc"},
		{"itself", `\newcommand{\x}[1]{\x{(#1)}}a \x{b}`, "a " + strings.Repeat("(", 12) + "b" + strings.Repeat(")", 12)},
		{"unknown", `\foo[opt]{shown} on`, "shown on"},
		{"sections", `\section{A}\subsection{B}\section*{C}\section{D}\appendix\section{E}`, "1 A 1.1 B C 2 D A E"},
		{"references ahead", `See~\ref{b} and \autoref{b}.\section{A}\section{B}\label{b}`, "See 2 and Section 2 . 1 A 2 B"},
		{"short forms", `\acrodef{BLE}{Bluetooth Low Energy}\ac{BLE} \ac{BLE} \acp{BLE}`, "Bluetooth Low Energy (BLE) BLE BLEs"},
		{"short forms further down", `\ac{X} \acrodef{X}{Long}`, "Long (X)"},
		{"conditionals", `\iffalse no \iftrue x\fi\else yes\fi \newif\ifa \ifa b\else c\fi \atrue\ifa b\else c\fi`, "yescb"},
		{"verb", `\verb|a%b\c| \url{http://x/a%20b}`, `a%b\c http://x/a%20b`},
		{"environment", `\newenvironment{e}[1]{(#1:}{)}\begin{e}{t}body\end{e}`, "(t:body)"},
		{"theorem", `\newtheorem{thm}{Theorem}\begin{thm}[Me]\label{t}So.\end{thm}\ref{t}`, "Theorem 1 (Me). So. 1"},
		{"items", `\begin{enumerate}\item a\begin{enumerate}\item b\end{enumerate}\item c\end{enumerate}`, "1. a (a) b 2. c"},
		{"never closed", `\begin{itemize}\item a \textbf{b`, "a b"},
		{"ends too far out", `\begin{center}\begin{itemize}\item a\end{center} b`, "a b"},
		{"drawing", `\begin{tikzpicture}\draw (0,0);\end{tikzpicture}x`, "A drawing made in LaTeX (tikzpicture) is not shown x"},
		{"run-in heading", "\\paragraph{A.}\n\nText\n\nmore", "A. Text more"},
		{"authors", `\title{T}\author{A \and B}\maketitle`, "T A, B"},
		{"box", `\resizebox{1cm}{!}{in} \scalebox{2}{it}`, "in it"},
		{"footnote", `a\footnote{Why}.`, "a 1 . 1 Why"},
	} {
		if got := latexText(t, c.src, nil); got != c.want {
			t.Errorf("%s:\n got %q\nwant %q", c.name, got, c.want)
		}
	}
}

func TestLatexFiles(t *testing.T) {
	got := latexText(t, `\input{part} \cite{k,missing} \citet{k} \bibliography{r} \cite{late}`, map[string]string{
		"part.tex": "From a part.",
		"r.bib":    `@string{c = "Conf"} @article{k, title={A {Title}}, author = "Doe, Jane and Roe, Al", journal=c, year=2020}`,
	})
	for _, want := range []string{"From a part.", "Doe and Roe [ 1 ]", "References [1] Jane Doe, Al Roe. A Title. Conf . 2020.", "[2] missing [3] late"} {
		if !strings.Contains(got, want) {
			t.Errorf("%q is not in %q", want, got)
		}
	}
}

func TestLatexFormulas(t *testing.T) {
	src := `Inline $x^2$, \[ y \] \begin{equation}\label{e}\frac{a}{b}\end{equation}
\begin{align}a&=b\\c&=d\label{f}\end{align} \eqref{e} \eqref{f} \newcommand{\R}{\mathbb{R}}$\R$`
	l := latexPage(t, src, nil)
	n := 0
	for _, it := range l.Items {
		if it.Math != nil {
			n++
			if it.Math.W > 501 {
				t.Errorf("%q is %v wide", it.Text, it.Math.W)
			}
		}
	}
	if n != 5 {
		t.Errorf("%d formulas", n)
	}
	all := strings.Join(textsOf(l), " ")
	for _, want := range []string{"$x^2$", `\tag{1}`, `\tag{2}`, `\tag{3}`, "(1)", "(3)", `$\mathbb{R}$`} {
		if !strings.Contains(all, want) {
			t.Errorf("%q is not in %q", want, all)
		}
	}
}

// A fraction in the text keeps clear of the next line.
func TestLatexTallLines(t *testing.T) {
	l := latexPage(t, `a $\frac{a+b}{c+d}$ b\\ c`, nil)
	last := l.Items[len(l.Items)-1]
	if m := l.Items[1].Math; m == nil || m.Desc < 6 || last.Y-l.Items[1].Y < m.Desc+16 {
		t.Errorf("formula %+v, the next line %v under it", m, last.Y-l.Items[1].Y)
	}
}

func TestLatexTable(t *testing.T) {
	l := latexPage(t, `\begin{tabular}{l|c}\hline a & \textbf{b} \\ \multicolumn{2}{c}{wide} \\ \cline{2-2} & $x$\end{tabular}`, nil)
	if got := strings.Join(textsOf(l), " "); got != "a b wide $x$" {
		t.Errorf("got %q", got)
	}
	boxes := 0
	for _, it := range l.Items {
		if it.Kind == mdBox {
			boxes++
		}
	}
	if boxes != 3 {
		t.Errorf("%d lines", boxes)
	}
}

// A document made to run on ends all the same.
func TestLatexEnds(t *testing.T) {
	for _, src := range []string{
		`\def\a{\a\a}\a`, `\def\a#1{\b{#1#1}\b{#1#1}}\def\b#1{\a{#1#1}\a{#1}}\a{xxxxxxxx}`, strings.Repeat(`\begin{quote}`, 5000), strings.Repeat("{", 100000),
		strings.Repeat(`\textbf{`, 3000), strings.Repeat(`\footnote{`, 300), `\newenvironment{a}{\begin{a}}{}\begin{a}`, `\input{main}`, `\def`, `\begin`, `\`, `$`, `\[`, `\item`, `&\\`, `\begin{tabular}`, `\multicolumn{0}{}{}`, `\'`, `\verb`, `\begin{tabular}{*{99}{*{99}{*{99}{l}}}}a\end{tabular}`,
		`\footnote{\footnote{a}}`, `\newcommand{\n}{\footnote{\n}}\n`, `\cmidrule`, `\color`, "\\cite{}", `\begin{document}`, `\left(`, `$\frac$`, `@`,
	} {
		start := time.Now()
		latexPage(t, src, map[string]string{"main.tex": `\input{main}\input{main}`})
		if d := time.Since(start); d > 5*time.Second {
			t.Errorf("%.30q took %v", src, d)
		}
	}
}

// LAM_TEX names documents to try, as in LAM_TEX=~/paper/*.tex.
func TestLatexDocuments(t *testing.T) {
	names, _ := filepath.Glob(os.Getenv("LAM_TEX"))
	for _, name := range names {
		data, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		start := time.Now()
		doc := parseLatex(string(data), newTexFiles(name, func(n string, _ int64) ([]byte, error) { return os.ReadFile(n) }))
		read := time.Since(start)
		l := layoutLatex(doc, 760, 16, fakeRuler, newTexSetter())
		t.Logf("%s: read in %v, set in %v, %d items, %v high", name, read, time.Since(start)-read, len(l.Items), l.Height)
	}
}
