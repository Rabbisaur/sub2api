package service

import "github.com/gin-gonic/gin"

// gin.SetMode writes a package-level global; calling it from parallel tests is a
// data race. Set it once, before any test runs, instead.
func init() {
	gin.SetMode(gin.TestMode)
}
