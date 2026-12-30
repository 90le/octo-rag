package container

import (
	octoIM "github.com/Tencent/WeKnora/internal/im/octo"
	"gorm.io/gorm"

	"github.com/Tencent/WeKnora/internal/im"
	"github.com/Tencent/WeKnora/internal/octobusiness"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
)

func newOctoBusinessPort(db *gorm.DB, business *octobusiness.Service) im.OctoBusinessPort {
	return octoIM.NewBusinessPort(db, business)
}

func newOctoIntegrationPort(db *gorm.DB, knowledge interfaces.KnowledgeService) im.OctoIntegrationPort {
	return octoIM.NewIntegrationPort(db, knowledge)
}
