package api

import (
	"net/http"

	"github.com/gin-gonic/gin"
	"github.com/mcpjungle/mcpjungle/internal/model"
)

func (s *Server) listMcpClientsHandler() gin.HandlerFunc {
	return func(c *gin.Context) {
		clients, err := s.mcpClientService.ListClients()
		if err != nil {
			handleServiceError(c, err)
			return
		}
		// Surface both the configured tool group bindings and the servers they
		// currently grant so operators can spot drift.
		for _, client := range clients {
			s.resolveClientToolGroups(client)
		}
		c.JSON(http.StatusOK, clients)
	}
}

func (s *Server) createMcpClientHandler() gin.HandlerFunc {
	return func(c *gin.Context) {
		var req model.McpClient
		if err := c.ShouldBindJSON(&req); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "invalid request body"})
			return
		}
		if req.Name == "" {
			c.JSON(http.StatusBadRequest, gin.H{"error": "name is required"})
			return
		}
		// TODO: if allow list in the request is null, convert it to an empty JSON array
		client, err := s.mcpClientService.CreateClient(req)
		if err != nil {
			handleServiceError(c, err)
			return
		}
		s.resolveClientToolGroups(client)
		c.JSON(http.StatusCreated, client)
	}
}

func (s *Server) deleteMcpClientHandler() gin.HandlerFunc {
	return func(c *gin.Context) {
		name := c.Param("name")
		if name == "" {
			c.JSON(http.StatusBadRequest, gin.H{"error": "name is required"})
			return
		}
		if err := s.mcpClientService.DeleteClient(name); err != nil {
			handleServiceError(c, err)
			return
		}
		c.Status(http.StatusNoContent)
	}
}

func (s *Server) updateMcpClientHandler() gin.HandlerFunc {
	return func(c *gin.Context) {
		name := c.Param("name")
		if name == "" {
			c.JSON(http.StatusBadRequest, gin.H{"error": "name is required"})
			return
		}
		var req model.McpClient
		if err := c.ShouldBindJSON(&req); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "invalid request body"})
			return
		}
		req.Name = name // Ensure the name from the URL is used

		resp, err := s.mcpClientService.UpdateClient(req)
		if err != nil {
			handleServiceError(c, err)
			return
		}
		c.JSON(http.StatusOK, resp)
	}
}
