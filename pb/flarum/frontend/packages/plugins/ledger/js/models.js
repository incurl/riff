// The Points Ledger extension's JSON:API models.
//
// Three types, each registered with `new Extend.Store().add(type, Model)`
// — which is what the store requires before it will hold a resource of
// that type. Without the registration `pushObject` throws "Pushing object
// of type `ledger-entries` not allowed" and the whole response is DROPPED:
// the page renders empty with a clean console, which is the same silent
// class the gamification port paid for with `ranks`.
//
// The accessors are MODEL METHODS because that is how the frontend reads
// them (`entry.amount()`), and a plain property would not exist.
import Model from 'flarum/common/Model';

/** One ledger row: a movement of points, in or out. */
export class LedgerEntry extends Model {
  amount() {
    return Model.attribute('amount').call(this);
  }

  actionType() {
    return Model.attribute('actionType').call(this);
  }

  /**
   * Which leg this row is, FROM THE READER'S SIDE: `credit` or `debit`.
   *
   * The server sends a positive amount and this direction, so the sign is
   * derived rather than trusted — see `utils/points.js::signedAmount`.
   */
  direction() {
    return Model.attribute('direction').call(this);
  }

  status() {
    return Model.attribute('status').call(this);
  }

  remark() {
    return Model.attribute('remark').call(this);
  }

  businessTargetId() {
    return Model.attribute('businessTargetId').call(this);
  }

  createdAt() {
    return Model.attribute('createdAt', Model.transformDate).call(this);
  }

  reverses() {
    return Model.attribute('reverses').call(this);
  }
}

/** One two-phase hold: value frozen for a redemption in progress. */
export class LedgerFreeze extends Model {
  freezeSn() {
    return Model.attribute('freezeSn').call(this);
  }

  amount() {
    return Model.attribute('amount').call(this);
  }

  status() {
    return Model.attribute('status').call(this);
  }

  privilege() {
    return Model.attribute('privilege').call(this);
  }

  businessOrder() {
    return Model.attribute('businessOrder').call(this);
  }

  expiresAt() {
    return Model.attribute('expiresAt', Model.transformDate).call(this);
  }

  createdAt() {
    return Model.attribute('createdAt', Model.transformDate).call(this);
  }
}

/** One entry in the privilege shop: what it costs and how long it lasts. */
export class LedgerPrivilege extends Model {
  privilege() {
    return Model.attribute('privilege').call(this);
  }

  cost() {
    return Model.attribute('cost').call(this);
  }

  /**
   * How many days the privilege lasts. ZERO MEANS PERMANENT, which is why
   * the shop renders "permanent" rather than "0 days".
   */
  days() {
    return Model.attribute('days').call(this);
  }

  enabled() {
    return Model.attribute('enabled').call(this);
  }
}
