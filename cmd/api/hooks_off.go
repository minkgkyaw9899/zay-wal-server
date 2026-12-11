//go:build !panichook

package main

import "github.com/labstack/echo/v5"

func registerTestHooks(*echo.Echo) {}
