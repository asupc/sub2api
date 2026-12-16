import overview from './overview'
import channels from './channels'
import accounts from './accounts'
import modelManifest from './modelManifest'
import credits from './credits'
import resources from './resources'
import ops from './ops'
import settings from './settings'
import audit from './audit'
import promptAudit from './promptAudit'
import plugins from './plugins'

export default {
  ...overview,
  ...channels,
  ...accounts,
  ...modelManifest,
  ...credits,
  ...resources,
  ...ops,
  ...settings,
  ...audit,
  ...promptAudit,
  ...plugins,
}
